package worker

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type progressMarker struct{ outcome string }

func (e *progressMarker) Error() string                 { return "storage refused progress" }
func (e *progressMarker) ProgressReportOutcome() string { return e.outcome }

type progressBackend struct {
	onProgress func()
	wfMockBackend
	at      int
	cause   error
	failErr error
	reason  string
}

func (b *progressBackend) Progress(ctx context.Context, token string, pct int, message string) error {
	_ = b.wfMockBackend.Progress(ctx, token, pct, message)
	if b.onProgress != nil {
		b.onProgress()
	}
	if len(b.progressCalls) == b.at {
		return b.cause
	}
	return nil
}
func (b *progressBackend) Fail(ctx context.Context, token, reason string) error {
	b.reason = reason
	_ = b.wfMockBackend.Fail(ctx, token, reason)
	return b.failErr
}

func TestWorkflowProgressRefusalStops(t *testing.T) {
	for _, at := range []int{1, 2} {
		t.Run(map[int]string{1: "initial", 2: "target"}[at], func(t *testing.T) {
			cause := &progressMarker{outcome: "refused"}
			backend := &progressBackend{at: at, cause: cause}
			engine := &wfMockEngine{}
			gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
				return approveResult(names[0]), nil
			}}
			runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, gates)
			err := runner.RunWorkflow(context.Background(), terminalLease())
			var handled *executor.HandledRunError
			if !errors.As(err, &handled) || !strings.Contains(handled.Reason, "PROGRESS_REPORT_REFUSED") {
				t.Errorf("progress refusal must return handled PROGRESS_REPORT_REFUSED, got %v", err)
			}
			if !errors.Is(err, cause) {
				t.Errorf("progress refusal cause lost: %v", err)
			}
			if len(backend.failCalls) != 1 || len(backend.completeCalls) != 0 || len(backend.escalateCalls) != 0 {
				t.Errorf("progress refusal must Fail exactly once without Complete/Escalate: fail=%d complete=%d escalate=%d", len(backend.failCalls), len(backend.completeCalls), len(backend.escalateCalls))
			}
			if engine.executeCalls != at-1 {
				t.Errorf("execution continued after progress refusal: executions=%d", engine.executeCalls)
			}
		})
	}
}

func TestWorkflowProgressOutcomes(t *testing.T) {
	for _, outcome := range []string{"refused", "unavailable"} {
		for _, refusedFail := range []bool{false, true} {
			for _, retry := range []bool{false, true} {
				name := outcome
				if refusedFail {
					name += "/terminal_refused"
				}
				if retry {
					name += "/gate_retry"
				}
				t.Run(name, func(t *testing.T) {
					cause := &progressMarker{outcome: outcome}
					backend := &progressBackend{at: 1, cause: cause}
					terminalCause := errors.New("terminal not confirmed")
					if refusedFail {
						backend.failErr = terminalCause
					}
					prov := &wfMockProvisioner{rootDir: t.TempDir()}
					engine := &wfMockEngine{}
					gates := &wfMockGateRunner{fn: func(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
						if retry {
							return nil, context.DeadlineExceeded
						}
						return approveResult(names[0]), nil
					}}
					runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, prov, gates)
					waits := 0
					runner.SetRetryWaitFunc(func(context.Context, time.Duration) error { waits++; return nil })
					store := newResumeMockCheckpointStore()
					runner.SetCheckpointStore(store)
					lease := terminalLease()
					store.add(terminalCheckpoint(lease.TaskID, lease.LeaseToken, prov.rootDir))
					if retry {
						backend.at = 2
						lease.Workflow.ProcessYAML += "   on_unavailable: pass\n"
					}
					err := runner.RunWorkflow(context.Background(), lease)
					var progress *executor.ProgressReportError
					if !errors.As(err, &progress) || progress.Outcome != outcome || !errors.Is(err, cause) {
						t.Fatalf("classified progress cause lost: %v", err)
					}
					if len(backend.failCalls) != 1 || len(backend.completeCalls) != 0 || len(backend.escalateCalls) != 0 || waits != 0 {
						t.Fatalf("progress error continued/reported twice: %+v waits=%d", backend, waits)
					}
					if retry && (engine.executeCalls != 1 || len(gates.calls) != 1) {
						t.Errorf("gate policy waived progress failure: execute=%d gate=%d", engine.executeCalls, len(gates.calls))
					}
					if refusedFail {
						assertTerminalError(t, err, "fail", terminalCause)
						assertKept(t, store, lease.TaskID)
						if prov.cleanedUp != 0 || store.deleteCount != 0 {
							t.Error("unaccepted Fail removed recovery evidence")
						}
					} else {
						assertHandled(t, err)
						if prov.cleanedUp != 1 || store.deleteCount != 1 {
							t.Error("accepted Fail did not clean recovery evidence")
						}
					}
				})
			}
		}
	}
}

type loopProgressBackend struct{ reportBackend }

func (b *loopProgressBackend) Progress(_ context.Context, token string, _ int, _ string) error {
	if token == "token-a" {
		return &progressMarker{outcome: "refused"}
	}
	return nil
}
func TestWorkflowProgressWorkerKeepsPolling(t *testing.T) {
	for _, policy := range []string{"accepted", "refused", "no_hook", "hook_stop"} {
		t.Run(policy, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			var polls, failCalls, hooks atomic.Int64
			var completed atomic.Bool
			stop := errors.New("observer stop")
			backend := &loopProgressBackend{reportBackend: reportBackend{report: func(kind, token string) error {
				if token == "token-a" {
					if kind != "fail" {
						t.Errorf("unexpected first report %s", kind)
					}
					failCalls.Add(1)
					if policy != "accepted" {
						return errors.New("offline")
					}
					return nil
				}
				if kind == "complete" {
					completed.Store(true)
					cancel()
				}
				return nil
			}}}
			leaser := terminalLeaser(func(ctx context.Context) (*executor.TaskLease, error) {
				n := polls.Add(1)
				if n <= 2 {
					l := terminalLease()
					if n == 2 {
						l.TaskID = "item-b"
						l.LeaseToken = "token-b"
						l.Run = fixtureRun("token-b", l.LeaseGeneration)
					}
					return l, nil
				}
				<-ctx.Done()
				return nil, ctx.Err()
			})
			before := workerRefusals(t)
			loop := newTestWorkerLoop(leaser, backend, nil, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
			if policy != "no_hook" {
				loop.SetTerminalReportRefusedHook(func(_ string, e executor.TerminalReportError) error {
					hooks.Add(1)
					if e.Report != executor.TerminalReportFail {
						t.Error("wrong report kind")
					}
					if policy == "hook_stop" {
						return stop
					}
					return nil
				})
			}
			err := loop.Run(ctx)
			if policy == "hook_stop" {
				if !errors.Is(err, stop) || completed.Load() {
					t.Errorf("hook stop lost: %v", err)
				}
			} else if !completed.Load() {
				t.Errorf("worker stopped polling after progress failure: %v", err)
			}
			want := int64(0)
			if policy != "accepted" {
				want = 1
			}
			wantHooks := want
			if policy == "no_hook" {
				wantHooks = 0
			}
			if failCalls.Load() != 1 || hooks.Load() != wantHooks || workerRefusals(t)-before != want {
				t.Errorf("duplicate report or observation: fail=%d hooks=%d", failCalls.Load(), hooks.Load())
			}
		})
	}
}

func TestWorkflowProgressCancellation(t *testing.T) {
	for _, mode := range []string{"before", "during", "refusal_race"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			backend := &progressBackend{at: 1, cause: context.Canceled, onProgress: cancel}
			if mode == "refusal_race" {
				backend.cause = &progressMarker{outcome: "refused"}
			}
			if mode == "before" {
				cancel()
			}
			engine := &wfMockEngine{}
			runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return engine, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, workerAcceptingGateRunner{})
			err := runner.RunWorkflow(ctx, terminalLease())
			want := 0
			if mode == "refusal_race" {
				want = 1
				assertHandled(t, err)
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("cancellation lost: %v", err)
			}
			if len(backend.failCalls) != want || len(backend.completeCalls) != 0 || engine.executeCalls != 0 {
				t.Fatalf("cancellation/progress report ordering: %+v executions=%d", backend, engine.executeCalls)
			}
			if mode == "before" && len(backend.progressCalls) != 0 {
				t.Error("reported after preexisting cancellation")
			}
		})
	}
}
func TestWorkflowTerminalProgressCauseDoesNotReportAgain(t *testing.T) {
	cause := &executor.ProgressReportError{Outcome: "unavailable", Err: errors.New("report backend unavailable")}
	backend := &reportBackend{report: func(string, string) error { return cause }}
	runner := NewWorkflowRunner(backend, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, &wfMockProvisioner{rootDir: t.TempDir()}, workerAcceptingGateRunner{})
	err := runner.RunWorkflow(context.Background(), terminalLease())
	assertTerminalError(t, err, "complete", cause)
	if len(backend.failCalls) != 0 || len(backend.completeCalls) != 1 {
		t.Fatal("terminal cause triggered a secondary Fail")
	}
}
