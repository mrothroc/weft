package dispatch_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

type enqueueAcceptanceProbe struct {
	*collaborators
	cause error
}

func (q *enqueueAcceptanceProbe) SubmitTask(ctx context.Context, req dispatch.EnqueueRequest) error {
	if err := q.collaborators.SubmitTask(ctx, req); err != nil {
		return err
	}
	return q.cause
}

func TestPreparedEnqueueUnknownSubmissionHoldsSession(t *testing.T) {
	for name, cause := range map[string]error{
		"lost_ack":  errors.New("acknowledgement lost after acceptance"),
		"cancelled": context.Canceled,
		"deadline":  context.DeadlineExceeded,
	} {
		t.Run(name, func(t *testing.T) {
			c := &collaborators{}
			q := &enqueueAcceptanceProbe{collaborators: c, cause: cause}
			reads := 0
			if name == "lost_ack" {
				q.cause = nil
				q.receiptProviderFor(q).Hooks.After = func(_ context.Context, method string) error {
					if method == daemonproto.MethodDispatchLifecycleRead {
						reads++
					}
					if method == hostproto.MethodEnqueue {
						return cause
					}
					return nil
				}
			}
			s := dispatch.NewService(dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: q, WorkSessionBeginner: c, EventSubscriber: c})
			p, err := s.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine"}, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			c.effects = nil
			first, err := p.Submit(t.Context())
			p.FinalizeSession(t.Context())
			p.FinalizeSession(t.Context())
			// Token-safe errors and diagnostics: retain the private cause without rendering provider text.
			if err == nil || !errors.Is(err, cause) || strings.Contains(err.Error(), cause.Error()) {
				t.Fatalf("submit error=%v; want %v", err, cause)
			}
			if len(c.requests) != 1 || len(c.ends) != 0 {
				t.Fatalf("accepted requests=%d session ends=%v", len(c.requests), c.ends)
			}
			requireEffects(t, c, "submit")
			if name == "lost_ack" {
				before := reads
				retry, e := s.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: first.AdmissionKey}, dispatch.ConfigSnapshot{})
				if e != nil {
					t.Fatal(e)
				}
				out, e := retry.Submit(t.Context())
				retry.FinalizeSession(t.Context())
				// Exact reconciliation state machine: a retained acceptance settles through a receipt read without another enqueue.
				if e != nil || reads <= before || out.SubmissionOutcome != dispatch.SubmissionAccepted || out.RunID != first.RunID || out.SessionID != first.SessionID || len(c.requests) != 1 || len(c.ends) != 0 {
					t.Fatalf("receipt replay=%+v err=%v reads=%d requests=%d", out, e, reads, len(c.requests))
				}
			}
		})
	}
}

func enqueueSubmissionFields(t *testing.T, out dispatch.EnqueueOutcome) map[string]any {
	t.Helper()
	raw, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	return fields
}

func TestPreparedEnqueueSubmissionEvidence(t *testing.T) {
	cause := errors.New("provider refused")
	for _, disposition := range []dispatch.SubmissionDisposition{dispatch.SubmissionAccepted, dispatch.SubmissionRejected, dispatch.SubmissionUnknown} {
		t.Run(string(disposition), func(t *testing.T) {
			c := &collaborators{}
			q := &enqueueAcceptanceProbe{collaborators: c}
			if disposition != dispatch.SubmissionAccepted {
				q.cause = fmt.Errorf("wrapped: %w", &dispatch.SubmissionError{Disposition: disposition, Cause: cause})
			}
			var cancel context.CancelFunc
			ctx, cancel := context.WithCancel(t.Context())
			s := dispatch.NewService(dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: q, WorkSessionBeginner: c, EventSubscriber: c})
			p, err := s.PrepareEnqueue(ctx, dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine"}, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			c.effects = nil
			out, err := p.Submit(ctx)
			cancel()
			p.FinalizeSession(ctx)
			p.FinalizeSession(ctx)
			fields := enqueueSubmissionFields(t, out)
			if fields["submission_outcome"] != string(disposition) || out.RunID == "" || out.AdmissionKey == "" || out.SessionID != "session-task" {
				t.Fatalf("outcome=%+v fields=%v error=%v", out, fields, err)
			}
			if disposition == dispatch.SubmissionAccepted {
				if err != nil || out.Status != "enqueued" || len(c.ends) != 0 {
					t.Fatalf("accepted=%+v err=%v ends=%v", out, err, c.ends)
				}
				requireEffects(t, c, "submit", "subscribe")
			} else {
				if !errors.Is(err, cause) || fields["submission_error"] == "" {
					t.Fatalf("lost cause/result: %+v %v", out, err)
				}
				if disposition == dispatch.SubmissionRejected {
					if out.Status != "enqueue_rejected" || len(c.ends) != 1 {
						t.Fatalf("rejection=%+v ends=%v", out, c.ends)
					}
					requireEffects(t, c, "submit", "end")
				} else {
					if out.Status != "submission_unknown" || !strings.Contains(out.Hint, "same admission_key") || len(c.ends) != 0 {
						t.Fatalf("unknown=%+v ends=%v", out, c.ends)
					}
					requireEffects(t, c, "submit")
				}
			}
			before := append([]string(nil), c.effects...)
			if _, err := p.Submit(t.Context()); err == nil {
				t.Fatal("duplicate Submit succeeded")
			}
			if !reflect.DeepEqual(before, c.effects) {
				t.Fatal("duplicate Submit had effects")
			}
		})
	}
}

func TestPreparedEnqueueUnknownRetryFrozenRequest(t *testing.T) {
	c := &collaborators{}
	q := &enqueueAcceptanceProbe{collaborators: c, cause: context.DeadlineExceeded}
	when := time.Date(2026, 10, 17, 1, 2, 3, 456, time.UTC)
	mints := 0
	deps := dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: q, WorkSessionBeginner: c, Now: func() time.Time { return when }, MintRunID: func() string { mints++; return "frozen-run" }}
	input := dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", ProviderOptions: map[string]string{"opaque": "value"}}
	p, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	first, err := p.Submit(t.Context())
	p.FinalizeSession(t.Context())
	if !errors.Is(err, context.DeadlineExceeded) || first.Status != "submission_unknown" {
		t.Fatalf("first=%+v error=%v", first, err)
	}
	input.AdmissionKey = first.AdmissionKey
	when = when.Add(time.Hour)
	q.cause = nil
	c.effects = nil
	retry, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	// A replay finalized without submission must not close the held session.
	retry.FinalizeSession(t.Context())
	retry, err = dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	out, err := retry.Submit(t.Context())
	retry.FinalizeSession(t.Context())
	// Exact reconciliation state machine: absent acceptance permits only the same frozen candidate under a current fence.
	if err != nil || out.SubmissionOutcome != dispatch.SubmissionAccepted || mints != 1 || out.RunID != first.RunID || out.AdmissionKey != first.AdmissionKey || out.SessionID != first.SessionID || out.DispatchedAt != first.DispatchedAt {
		t.Fatalf("retry=%+v first=%+v mints=%d error=%v", out, first, mints, err)
	}
	// Exact reconciliation state machine: before-effect retry resends once with identical frozen bytes.
	if len(c.ends) != 0 || len(c.requests) != 2 || !reflect.DeepEqual(c.requests[0], c.requests[1]) {
		t.Fatalf("requests=%+v ends=%v", c.requests, c.ends)
	}
	// Exact reconciliation state machine: reconciliation repeats enqueue only when its receipt is absent.
	requireEffects(t, c, "submit")
}

func TestPreparedEnqueueReplayErrorsHoldSession(t *testing.T) {
	for _, mode := range []string{"rejected", "binding", "stamp"} {
		t.Run(mode, func(t *testing.T) {
			c := &collaborators{}
			q := &enqueueAcceptanceProbe{collaborators: c, cause: context.DeadlineExceeded}
			var bindingErr error
			when := time.Now().UTC()
			deps := dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: q, WorkSessionBeginner: c, Now: func() time.Time { return when }, ValidateBindings: func(string) error { return bindingErr }}
			input := dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "key"}
			p, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			_, _ = p.Submit(t.Context())
			p.FinalizeSession(t.Context())
			retry, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "rejected":
				q.cause = &dispatch.SubmissionError{Disposition: dispatch.SubmissionRejected, Cause: errors.New("forbidden now")}
			case "binding":
				bindingErr = errors.New("restart required")
			case "stamp":
				when = time.Time{}
			}
			out, err := retry.Submit(t.Context())
			retry.FinalizeSession(t.Context())
			if err == nil || out.Status != "submission_unknown" || len(c.ends) != 0 {
				t.Fatalf("retry=%+v error=%v ends=%v", out, err, c.ends)
			}
			if bindingErr != nil && !errors.Is(err, bindingErr) {
				t.Fatalf("binding cause lost: %v", err)
			}
		})
	}
}

func TestPreparedEnqueueFreshPreSubmissionFailureHolds(t *testing.T) {
	for _, mode := range []string{"binding", "stamp"} {
		t.Run(mode, func(t *testing.T) {
			c := &collaborators{}
			var bindingErr error
			when := time.Now().UTC()
			s := dispatch.NewService(dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: c, WorkSessionBeginner: c, ValidateBindings: func(string) error { return bindingErr }, Now: func() time.Time { return when }})
			p, err := s.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine"}, dispatch.ConfigSnapshot{})
			if err != nil {
				t.Fatal(err)
			}
			if mode == "binding" {
				bindingErr = errors.New("restart required")
			} else {
				when = time.Time{}
			}
			out, err := p.Submit(t.Context())
			p.FinalizeSession(t.Context())
			if err == nil || out.Status != "submission_unknown" || len(c.ends) != 0 || len(c.requests) != 0 {
				t.Fatalf("out=%+v err=%v ends=%v requests=%v", out, err, c.ends, c.requests)
			}
		})
	}
}

func TestPreparedEnqueueReplayPrecedesFreshPolicy(t *testing.T) {
	c := &collaborators{}
	q := &enqueueAcceptanceProbe{collaborators: c}
	q.receiptProviderFor(q).Hooks.After = func(_ context.Context, method string) error {
		if method == hostproto.MethodEnqueue {
			return context.DeadlineExceeded
		}
		return nil
	}
	allowed := true
	deps := dispatch.Deps{ProcessResolver: fixtureresolver.New(t), ProjectRoot: t.TempDir(), Enqueuer: q, WorkSessionBeginner: c, Hydration: &dispatch.DispatchDeps{Lifecycle: c, Hydrator: c}, PrerequisitePolicy: func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		return dispatch.PrerequisiteResult{MayBegin: allowed, Reason: "state advanced"}, nil
	}}
	input := dispatch.EnqueueInput{TaskID: "task", Workflow: "simple-pipeline", Prompt: "payload", Executor: "engine", AdmissionKey: "key"}
	p, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = p.Submit(t.Context())
	p.FinalizeSession(t.Context())
	allowed = false
	q.cause = nil
	c.effects = nil
	retry, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{})
	if err != nil {
		t.Fatalf("matching replay blocked by fresh policy: %v", err)
	}
	// Exact reconciliation state machine: historical acceptance reconciles before mutable first-admission policy.
	if out, err := retry.Submit(t.Context()); err != nil || out.SubmissionOutcome != dispatch.SubmissionAccepted || len(c.requests) != 1 {
		t.Fatal(err)
	}
	retry.FinalizeSession(t.Context())
	requireEffects(t, c)
	input.AdmissionKey = "new-operation"
	if _, err := dispatch.NewService(deps).PrepareEnqueue(t.Context(), input, dispatch.ConfigSnapshot{}); err == nil {
		t.Fatal("new admission bypassed policy")
	}
}
