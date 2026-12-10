package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

type terminalLossProvisioner struct {
	reportTestProvisioner
	lose         func()
	cleanupCalls int
}

func (p *terminalLossProvisioner) Cleanup(context.Context, *Workspace) error {
	p.cleanupCalls++
	p.cleaned = true
	p.lose()
	return nil
}

func TestRuntimeConfirmedTerminalPrecedesCleanupLoss(t *testing.T) {
	for _, path := range []string{"complete", "timeout", "ack", "provision", "engine", "credential", "gate_fail", "progress_fail", "human", "budget", "unavailable"} {
		t.Run(path, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(context.Background())
			defer cancel(nil)
			lost := &LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}
			injected := false
			lose := func() { injected = true; cancel(lost) }
			source := &reportTestSource{}
			prov := &terminalLossProvisioner{reportTestProvisioner: reportTestProvisioner{root: t.TempDir()}, lose: lose}
			lease := newTestLease()
			lease.Contract.RevisionBudget = 0
			var engine RuntimeEngine = &stubEngine{}
			gates := &stubGateRunner{}
			wantCalls := []string{"fail"}
			switch path {
			case "complete":
				wantCalls = []string{"complete"}
			case "timeout":
				lease.Contract.ExecutionTimeout = time.Millisecond
				engine = &blockingEngine{}
				wantCalls = []string{"fail"}
			case "ack":
				source.ackErr = errors.New("ack failed")
			case "provision":
				prov.err = errors.New("provision failed")
			case "engine":
				engine = &stubEngine{executeErr: errors.New("engine failed")}
			case "credential":
				wantCalls = []string{"fail"}
			case "gate_fail":
				gates.err = errors.New("gate failed")
				wantCalls = []string{"fail"}
			case "progress_fail":
				lease.Contract.RevisionBudget = 2
				gates.results = []gate.RunResult{{Accepted: false}}
				source.progressErr = &ProgressReportError{Outcome: ProgressReportRefused, Err: errors.New("progress refused")}
				wantCalls = []string{"fail"}
			case "human", "budget":
				wantCalls = []string{"escalate"}
				gates.results = []gate.RunResult{{Accepted: false}}
				if path == "human" {
					wantCalls = []string{"escalate"}
				}
			case "unavailable":
				gates.err = &gate.EvaluationError{Reason: "transport_failure", Class: gate.UnavailabilityUnavailable, Err: errors.New("unavailable")}
				wantCalls = []string{"escalate"}
			}
			rt := NewRunnerRuntime(lease, prov, engine, gates, source)
			rt.retryWaitFunc = func(context.Context, time.Duration) error { return nil }
			if path == "human" {
				rt.SetEscalationClassifier(stubEscalationClassifier{})
			}
			if path == "credential" {
				secret := "precedence-secret-value"
				if err := os.WriteFile(filepath.Join(prov.root, "evidence.txt"), []byte(secret), 0600); err != nil {
					t.Fatal(err)
				}
				rt.SetSecurityPolicy(&SecurityPolicy{Credentials: map[string]string{"TOKEN": secret}})
			}
			rt.onTransition = func(_, to RunnerState) {
				// These paths preserve the workspace, or have no assigned workspace.
				// Inject only after their final required report was actually accepted.
				if to == StateReport && reflect.DeepEqual(source.calls, wantCalls) {
					lose()
				}
			}
			store := newMockCheckpointStore()
			rt.SetCheckpointStore(store)
			if err := store.SaveCheckpoint(ctx, BuildGateCheckpoint(GateCheckpointParams{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, WorkspacePath: prov.root})); err != nil {
				t.Fatal(err)
			}
			err := rt.Run(ctx)
			if !injected || !errors.Is(context.Cause(ctx), ErrLeaseLost) {
				t.Fatal("late loss injection was not reached")
			}
			switch path {
			case "complete":
				if err != nil {
					t.Fatalf("confirmed completion overwritten by cleanup loss: %v", err)
				}
			case "timeout":
				if !errors.Is(err, ErrExecutionTimeout) || errors.Is(err, ErrLeaseLost) {
					t.Fatalf("confirmed timeout overwritten by cleanup loss: %v", err)
				}
			default:
				var handled *HandledRunError
				if !errors.As(err, &handled) || errors.Is(err, ErrLeaseLost) {
					t.Fatalf("confirmed handled outcome overwritten by late loss: %v", err)
				}
			}
			if !reflect.DeepEqual(source.calls, wantCalls) || store.deleteCount != 1 || store.get(lease.TaskID) != nil || prov.cleanupCalls > 1 {
				t.Fatalf("late loss caused repeat report or recovery deletion: reports=%v deletes=%d cleanup=%d", source.calls, store.deleteCount, prov.cleanupCalls)
			}
			if (path == "complete" || path == "timeout") && prov.cleanupCalls != 1 {
				t.Fatal("test did not inject loss during real cleanup")
			}
		})
	}
}
