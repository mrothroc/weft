package worker

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

type cancellationProvisioner struct{ interrupt func() error }

func (p cancellationProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return nil, p.interrupt()
}
func (p cancellationProvisioner) Cleanup(context.Context, *executor.Workspace) error { return nil }

type cancellationRehydrator struct{ interrupt func() error }

func (p cancellationRehydrator) Rehydrate(context.Context, string, string) (string, error) {
	return "", p.interrupt()
}

// Stop within the operation, after the worker has entered the affected path.
// The live-parent rows separately exercise wrapped sentinel classification.
func interruption(t *testing.T, mode string) (context.Context, func() error, error) {
	t.Helper()
	switch mode {
	case "parent_cancel", "parent_cancel_opaque":
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		return ctx, func() error {
			cancel()
			if mode == "parent_cancel_opaque" {
				return errors.New("transport closed")
			}
			return fmt.Errorf("operation interrupted: %w", ctx.Err())
		}, context.Canceled
	case "parent_deadline":
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		t.Cleanup(cancel)
		return ctx, func() error { <-ctx.Done(); return fmt.Errorf("operation interrupted: %w", ctx.Err()) }, context.DeadlineExceeded
	default:
		cause := context.Canceled
		if mode == "wrapped_deadline" {
			cause = context.DeadlineExceeded
		}
		return context.Background(), func() error { return fmt.Errorf("operation interrupted: %w", cause) }, cause
	}
}

func assertWorkerInterruption(t *testing.T, w *WorkerLoop, backend *reportBackend, store *resumeMockCheckpointStore, err, want error, before map[string]int64, refusals int64) {
	t.Helper()
	var refused *executor.TerminalReportError
	if !errors.Is(err, want) || errors.As(err, &refused) {
		t.Errorf("outcome=%T %v, want context error %v without refusal", err, err, want)
	}
	calls := 0
	w.SetTerminalReportRefusedHook(func(string, executor.TerminalReportError) error { calls++; return nil })
	if e := w.observeTerminalReport("task-a", err); e != nil {
		t.Error(e)
	}
	if calls != 0 || GlobalWorkerMetrics.TerminalReportRefusedTotal.Load() != refusals {
		t.Errorf("shutdown counted as refusal: hooks=%d counter delta=%d", calls, GlobalWorkerMetrics.TerminalReportRefusedTotal.Load()-refusals)
	}
	if len(backend.failCalls)+len(backend.escalateCalls)+len(backend.completeCalls) != 0 {
		t.Errorf("shutdown issued reports: fail=%d escalate=%d complete=%d", len(backend.failCalls), len(backend.escalateCalls), len(backend.completeCalls))
	}
	assertKept(t, store, "task-a")
	assertDeleteDeltas(t, before, 0, 0, 0)
	after := checkpointCounts(t)
	for _, key := range []string{"resume_success_total", "resume_fail_total"} {
		if after[key] != before[key] {
			t.Errorf("%s delta=%d, want 0 for interrupted attempt", key, after[key]-before[key])
		}
	}
}

func TestResumeCancellationKeepsCheckpoint(t *testing.T) {
	for _, mode := range []string{"parent_cancel", "parent_cancel_opaque", "parent_deadline", "wrapped_cancel", "wrapped_deadline"} {
		t.Run(mode, func(t *testing.T) {
			logs := terminalLogs(t)
			store := newResumeMockCheckpointStore()
			cp := terminalCheckpoint("task-a", "token-a", t.TempDir())
			store.add(cp)
			backend := &reportBackend{report: func(string, string) error { return nil }}
			var interrupt func() error
			reached := false
			gr := &wfMockGateRunner{fn: func(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
				reached = true
				return nil, interrupt()
			}}
			w := newTestWorkerLoop(nil, backend, nil, nil, nil, gr, WorkerIdentity{}, 1, 0, 0)
			w.SetCheckpointStore(store)
			w.leaser.(*fixtureRenewalLeaser).resolver = store
			before := checkpointCounts(t)
			refusals := GlobalWorkerMetrics.TerminalReportRefusedTotal.Load()
			ctx, stop, want := interruption(t, mode)
			interrupt = stop
			err := w.processCheckpoint(ctx, &cp)
			if !reached {
				t.Fatal("did not interrupt an in-flight gate resume")
			}
			assertWorkerInterruption(t, w, backend, store, err, want, before, refusals)
			if strings.Contains(logs.text(), "checkpoint resume failed") || strings.Contains(logs.text(), "checkpoint resume succeeded") {
				t.Errorf("shutdown logged terminal resume outcome: %s", logs.text())
			}
		})
	}
}

func TestWorkerFallbackCancellation(t *testing.T) {
	for _, path := range []string{"workflow", "engine_factory"} {
		t.Run(path, func(t *testing.T) {
			for _, mode := range []string{"parent_cancel", "parent_cancel_opaque", "parent_deadline", "wrapped_cancel", "wrapped_deadline"} {
				t.Run(mode, func(t *testing.T) {
					logs := terminalLogs(t)
					store := newResumeMockCheckpointStore()
					root := t.TempDir()
					store.add(terminalCheckpoint("task-a", "token-a", root))
					backend := &reportBackend{report: func(string, string) error { return context.Canceled }}
					var interrupt func() error
					reached := false
					stopOperation := func() error { reached = true; return interrupt() }
					var prov executor.Provisioner = &wfMockProvisioner{rootDir: root}
					factory := func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }
					lease := terminalLease()
					if path == "workflow" {
						prov = cancellationProvisioner{interrupt: stopOperation}
					} else {
						lease.Workflow = nil
						factory = func(string) (executor.RuntimeEngine, error) { return nil, stopOperation() }
					}
					w := newTestWorkerLoop(nil, backend, nil, factory, prov, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, 0, 0)
					w.SetCheckpointStore(store)
					w.leaser.(*fixtureRenewalLeaser).resolver = store
					before := checkpointCounts(t)
					refusals := GlobalWorkerMetrics.TerminalReportRefusedTotal.Load()
					ctx, stop, want := interruption(t, mode)
					interrupt = stop
					err := w.runTask(ctx, lease)
					if !reached {
						t.Fatal("did not interrupt the requested worker path")
					}
					assertWorkerInterruption(t, w, backend, store, err, want, before, refusals)
					if strings.Contains(logs.text(), "terminal report refused") || strings.Contains(logs.text(), "workflow completed") {
						t.Errorf("shutdown logged reporting outcome: %s", logs.text())
					}
				})
			}
		})
	}
}

func TestResumeRehydrationCancellation(t *testing.T) {
	store := newResumeMockCheckpointStore()
	cp := terminalCheckpoint("task-a", "token-a", t.TempDir()+"/missing")
	cp.WorkspaceURI = "memory://workspace"
	store.add(cp)
	backend := &reportBackend{report: func(string, string) error { return nil }}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := newTestWorkerLoop(nil, backend, nil, nil, nil, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, 0, 0)
	w.SetCheckpointStore(store)
	w.leaser.(*fixtureRenewalLeaser).resolver = store
	w.SetWorkspaceRehydrator(cancellationRehydrator{interrupt: func() error { cancel(); return ctx.Err() }})
	before := checkpointCounts(t)
	refusals := GlobalWorkerMetrics.TerminalReportRefusedTotal.Load()
	err := w.processCheckpoint(ctx, &cp)
	assertWorkerInterruption(t, w, backend, store, err, context.Canceled, before, refusals)
}

func TestCancellationDoesNotHideTerminalRefusal(t *testing.T) {
	for _, path := range []string{"workflow", "resume"} {
		t.Run(path, func(t *testing.T) {
			for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
				t.Run(cause.Error(), func(t *testing.T) {
					store := newResumeMockCheckpointStore()
					root := t.TempDir()
					cp := terminalCheckpoint("task-a", "token-a", root)
					cp.PassedGates = []gate.GateResult{{GateName: "inspect", Passed: true}}
					store.add(cp)
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					backend := &reportBackend{report: func(kind, token string) error { cancel(); return fmt.Errorf("delivery: %w", cause) }}
					w := newTestWorkerLoop(nil, backend, nil, func(string) (executor.RuntimeEngine, error) { return &wfMockEngine{}, nil }, &wfMockProvisioner{rootDir: root}, workerAcceptingGateRunner{}, WorkerIdentity{}, 1, 0, 0)
					w.SetCheckpointStore(store)
					w.leaser.(*fixtureRenewalLeaser).resolver = store
					before := checkpointCounts(t)
					refusals := GlobalWorkerMetrics.TerminalReportRefusedTotal.Load()
					hooks := 0
					w.SetTerminalReportRefusedHook(func(_ string, e executor.TerminalReportError) error {
						hooks++
						if e.Report != executor.TerminalReportComplete || !errors.Is(e.Err, cause) {
							t.Errorf("hook=%+v", e)
						}
						return nil
					})
					var err error
					if path == "workflow" {
						err = w.runTask(ctx, terminalLease())
					} else {
						err = w.processCheckpoint(ctx, &cp)
					}
					assertTerminalError(t, err, "complete", cause)
					if e := w.observeTerminalReport(cp.TaskID, err); e != nil {
						t.Fatal(e)
					}
					if hooks != 1 || GlobalWorkerMetrics.TerminalReportRefusedTotal.Load()-refusals != 1 {
						t.Errorf("refusal hidden: hooks=%d delta=%d", hooks, GlobalWorkerMetrics.TerminalReportRefusedTotal.Load()-refusals)
					}
					if len(backend.completeCalls) != 1 || len(backend.failCalls) != 0 || len(backend.escalateCalls) != 0 {
						t.Fatal("secondary report after refused Complete")
					}
					assertKept(t, store, cp.TaskID)
					assertDeleteDeltas(t, before, 0, 0, 0)
					wantResumeFail := int64(0)
					if path == "resume" {
						wantResumeFail = 1
					}
					if checkpointCounts(t)["resume_fail_total"]-before["resume_fail_total"] != wantResumeFail {
						t.Error("refused resume metric changed")
					}
				})
			}
		})
	}
}
