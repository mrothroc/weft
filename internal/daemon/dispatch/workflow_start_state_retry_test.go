package dispatch

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func unavailableStart() error {
	return daemonproto.EncodeWorkflowStartStateError(&daemonproto.WorkflowStartUnavailableError{Message: "secret provider credential marker"})
}

func TestWorkflowStartStateRetry_Exhausted(t *testing.T) {
	var log bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	calls, waits := 0, 0
	resolver := startStateResolverFunc(func(context.Context, WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
		calls++
		if calls > 3 {
			return WorkflowStartStateAnswer{}, errors.New("unexpected fourth call")
		}
		return WorkflowStartStateAnswer{}, unavailableStart()
	})
	var delays []time.Duration
	_, err := resolveWorkflowStartStateWithRetry(t.Context(), resolver, WorkflowStartStateRequest{TaskID: "task"}, func(_ context.Context, d time.Duration) error {
		waits++
		delays = append(delays, d)
		return nil
	}, func(base time.Duration, attempt int) time.Duration {
		return base * time.Duration(1<<(attempt-1))
	})
	if calls != 3 || waits != 2 {
		t.Fatalf("retry bound violated: calls=%d waits=%d; want 3 calls and 2 waits", calls, waits)
	}
	if !reflect.DeepEqual(delays, []time.Duration{100 * time.Millisecond, 200 * time.Millisecond}) {
		t.Fatalf("backoff=%v", delays)
	}
	var unavailable *daemonproto.WorkflowStartUnavailableError
	if !errors.As(err, &unavailable) || !strings.Contains(err.Error(), "after 3 attempts") {
		t.Fatalf("exhaustion lost named unavailable error: %v", err)
	}
	for _, part := range []string{"retrying", "next_attempt=2", "next_attempt=3", "max_attempts=3", "exhausted", "outcome=provider_unavailable"} {
		if !strings.Contains(log.String(), part) {
			t.Errorf("missing log field %q: %s", part, log.String())
		}
	}
	if strings.Contains(log.String(), "secret") || strings.Contains(log.String(), "credential") {
		t.Fatal("provider diagnostic leaked into retry logs")
	}
	t.Logf("safe retry log:\n%s", log.String())
}

func TestWorkflowStartStateRetry_Cancellation(t *testing.T) {
	for _, phase := range []string{"before", "wait", "call", "success"} {
		t.Run(phase, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if phase == "before" {
				cancel()
			}
			calls := 0
			cause := unavailableStart()
			resolver := startStateResolverFunc(func(context.Context, WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
				calls++
				if phase == "call" || phase == "success" {
					cancel()
				}
				if phase == "success" {
					return WorkflowStartStateAnswer{StartState: "working"}, nil
				}
				return WorkflowStartStateAnswer{}, cause
			})
			answer, err := resolveWorkflowStartStateWithRetry(ctx, resolver, WorkflowStartStateRequest{}, func(ctx context.Context, delay time.Duration) error {
				cancel()
				return executor.WaitForRetryBackoff(ctx, delay)
			}, executor.BackoffDelay)
			wantCalls := 1
			if phase == "before" {
				wantCalls = 0
			}
			if !errors.Is(err, context.Canceled) || calls != wantCalls || answer.StartState != "" {
				t.Fatalf("cancellation: err=%v calls=%d answer=%+v", err, calls, answer)
			}
			if phase != "before" && phase != "success" && !errors.Is(err, cause) {
				t.Fatal("cancellation dropped provider cause")
			}
		})
	}
}

func TestWorkflowStartStateRetry_Deadline(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	deadline, _ := ctx.Deadline()
	calls := 0
	resolver := startStateResolverFunc(func(got context.Context, _ WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
		calls++
		d, ok := got.Deadline()
		if !ok || !d.Equal(deadline) {
			t.Fatal("retry reset the preparation deadline")
		}
		return WorkflowStartStateAnswer{}, unavailableStart()
	})
	_, err := resolveWorkflowStartStateWithRetry(ctx, resolver, WorkflowStartStateRequest{}, func(context.Context, time.Duration) error {
		t.Fatal("insufficient deadline must not wait")
		return nil
	}, func(time.Duration, int) time.Duration { return time.Hour })
	var unavailable *daemonproto.WorkflowStartUnavailableError
	if calls != 1 || !errors.As(err, &unavailable) {
		t.Fatalf("deadline shortage: calls=%d err=%v", calls, err)
	}
}

func TestWorkflowStartStateRetry_OutcomeChanges(t *testing.T) {
	for _, final := range []error{
		&daemonproto.WorkflowStartTaskNotFoundError{Message: "missing"},
		daemonproto.ErrorWithKind(daemonproto.CodeWorkflowStartDeclined, "declined", daemonproto.ErrorKindWorkflowStartDeclined),
		errors.New("unknown"),
		nil,
	} {
		calls, waits := 0, 0
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		deadline, _ := ctx.Deadline()
		empty, status := "", "opaque"
		req := WorkflowStartStateRequest{TaskID: "task", Status: &status, RecordedState: &empty}
		resolver := startStateResolverFunc(func(ctx context.Context, got WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
			if !reflect.DeepEqual(req, got) || req.Status != got.Status || req.RecordedState != got.RecordedState {
				t.Fatal("retry changed captured request identity/presence")
			}
			if d, _ := ctx.Deadline(); !d.Equal(deadline) {
				t.Fatal("retry changed context deadline")
			}
			calls++
			if calls == 1 {
				return WorkflowStartStateAnswer{}, unavailableStart()
			}
			return WorkflowStartStateAnswer{StartState: "working"}, final
		})
		answer, err := resolveWorkflowStartStateWithRetry(ctx, resolver, req, func(context.Context, time.Duration) error { waits++; return nil }, executor.BackoffDelay)
		if calls != 2 || waits != 1 || !errors.Is(err, final) || final == nil && answer.StartState != "working" {
			t.Fatalf("outcome change: calls=%d waits=%d err=%v", calls, waits, err)
		}
	}
}
