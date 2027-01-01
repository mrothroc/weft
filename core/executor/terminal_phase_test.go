package executor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

type terminalPhaseSource struct {
	MockTaskSource
	state func(context.Context) error
}

func (s *terminalPhaseSource) EnterWorkflowState(ctx context.Context, _, _, _ string) error {
	return s.state(ctx)
}

func phaseRequest() Finalization {
	return Finalization{Payload: TerminalPayload{Kind: TerminalReportComplete}, Entry: &TerminalEntry{From: "work", State: "done"}, Progress: &TerminalProgress{Percentage: 99, Message: "private-progress"}}
}

func TestTerminalPhaseLogsEachWriteDuration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logs bytes.Buffer
		ctx := WithTerminalTimingLogger(t.Context(), slog.New(slog.NewJSONHandler(&logs, nil)))
		s := &terminalPhaseSource{state: func(ctx context.Context) error {
			time.Sleep(700 * time.Millisecond)
			RecordTerminalTransport(ctx, 500*time.Millisecond)
			return nil
		}}
		s.ProgressFn = func(context.Context, string, int, string) error { time.Sleep(900 * time.Millisecond); return nil }
		s.CompleteFn = func(context.Context, string, RunResult) error { time.Sleep(1100 * time.Millisecond); return nil }
		f := NewRunFinalizer(ctx, RunFinalizerConfig{Source: s, Lease: TaskLease{LeaseToken: "private-token"}})
		r := phaseRequest()
		prepared, err := f.Prepare(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(100 * time.Millisecond)
		if err = ReportWorkflowState(prepared, s, "private-token", "work", "done"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(150 * time.Millisecond)
		if err = ReportProgress(prepared, s, "private-token", 99, r.Progress.Message); err != nil {
			t.Fatal(err)
		}
		time.Sleep(250 * time.Millisecond)
		for range 2 {
			if err = f.Finalize(prepared, r); err != nil {
				t.Fatal(err)
			}
		}
		lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
		if len(lines) != 4 || strings.Contains(logs.String(), "private-") {
			t.Fatalf("unexpected records %s", logs.String())
		}
		for i, line := range lines {
			var record map[string]any
			if err = json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatal(err)
			}
			if record["level"] != "INFO" || record["outcome"] != "accepted" {
				t.Fatal(line)
			}
			if i == 3 {
				if record["elapsed_us"] != 3200000.0 || record["setup_us"] != 100000.0 {
					t.Fatal(line)
				}
				continue
			}
			if record["operation"] != []string{"state", "progress", "complete"}[i] || record["duration_us"] != []float64{700000, 900000, 1100000}[i] {
				t.Fatal(line)
			}
			if i == 0 && record["transport_us"] != 500000.0 || i > 0 && record["gap_us"] != []float64{0, 150000, 250000}[i] {
				t.Fatal(line)
			}
		}
	})
}

func TestTerminalPhaseDeadlines(t *testing.T) {
	for _, tc := range []struct {
		name              string
		parent, gap, want time.Duration
	}{
		{"one_call", 30, 0, 5}, {"parent", 3, 0, 3}, {"outer", 30, 13, 15}, {"expired", 30, 15, 15},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), tc.parent*time.Second)
				defer cancel()
				s := &MockTaskSource{CompleteFn: func(ctx context.Context, _ string, _ RunResult) error { <-ctx.Done(); return ctx.Err() }}
				f := NewRunFinalizer(ctx, RunFinalizerConfig{Source: s})
				r := phaseRequest()
				start := time.Now()
				prepared, err := f.Prepare(ctx, r)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(tc.gap * time.Second)
				err = f.Finalize(prepared, r)
				wantAttempt := tc.gap < 15
				if wantAttempt && !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("stalled completion returned %v, want deadline exceeded", err)
				}
				if !wantAttempt && !TerminalReportWasUnsubmitted(err) {
					t.Fatalf("expired phase returned %v, want unsubmitted report", err)
				}
				if time.Since(start) != tc.want*time.Second || f.Receipt().Confirmed || f.Receipt().Attempted != wantAttempt {
					t.Fatalf("elapsed=%v receipt=%+v", time.Since(start), f.Receipt())
				}
			})
		})
	}
}

func TestTerminalPhaseNotificationStallStopsCompletion(t *testing.T) {
	for _, step := range []string{"state", "progress"} {
		t.Run(step, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				s := &terminalPhaseSource{state: func(ctx context.Context) error {
					if step == "state" {
						<-ctx.Done()
						return ctx.Err()
					}
					time.Sleep(2 * time.Second)
					return nil
				}}
				s.ProgressFn = func(ctx context.Context, _ string, _ int, _ string) error { <-ctx.Done(); return ctx.Err() }
				f := NewRunFinalizer(ctx, RunFinalizerConfig{Source: s})
				r := phaseRequest()
				start := time.Now()
				prepared, err := f.Prepare(ctx, r)
				if err != nil {
					t.Fatal(err)
				}
				err = ReportWorkflowState(prepared, s, "", "work", "done")
				want := 5 * time.Second
				if err == nil {
					want += 2 * time.Second
					err = ReportProgress(prepared, s, "", 99, r.Progress.Message)
				}
				if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != want {
					t.Fatalf("elapsed=%v err=%v", time.Since(start), err)
				}
				if err = f.FinishRun(ctx, err); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
				if err = f.Finalize(ctx, r); !errors.Is(err, context.DeadlineExceeded) || s.CompleteCalls != 0 || s.FailCalls != 0 {
					t.Fatalf("reopened after deadline: %v %+v", err, f.Receipt())
				}
			})
		})
	}
}
