package worker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

func TestWorkerFallbackDeliveryBaseline(t *testing.T) {
	t.Run("selected_failure", func(t *testing.T) {
		for _, path := range []string{"workflow", "factory"} {
			for _, delivery := range []string{"accepted", "refused", "unknown"} {
				t.Run(path+"/"+delivery, func(t *testing.T) {
					f := newWorkflowContractFixture(t)
					cause := errors.New("execution failed")
					reportCause := errors.New("delivery response lost")
					if path == "factory" {
						f.lease.Workflow = nil
						f.factoryErr = cause
					} else {
						f.engine.fn = func(context.Context, executor.TaskLease) (gate.StageOutput, error) { return gate.StageOutput{}, cause }
					}
					if delivery != "accepted" {
						f.backend.reportErr["fail"] = reportCause
						f.backend.commitBeforeError = delivery == "unknown"
					}
					// Prepare the private Git fixture before the report deadline.
					f.preallocated = &executor.Workspace{}
					loop := f.loop(true, nil)
					// The parent context has no deadline: the fail callback cancels it, and
					// the fallback must still deliver on its own bounded deadline. The
					// hang detector only cancels a run that never reaches the callback.
					ctx, cancel := context.WithCancel(context.Background())
					defer cancel()
					f.backend.after = func(kind string) {
						if kind != "fail" {
							t.Fatalf("unexpected fallback %s", kind)
						}
						cancel()
					}
					hung := make(chan struct{})
					detector := time.AfterFunc(eventWait(t), func() { close(hung); cancel() })
					err := loop.runTask(ctx, f.lease)
					if !detector.Stop() {
						<-hung
						t.Fatalf("runTask never reached the fail fallback within the hang bound: %v", err)
					}
					f.trace.wantReports(t, "fail")
					if f.backend.contextAfterCallback["fail"] != nil {
						t.Fatalf("selected fallback aborted by shutdown: %v", f.backend.contextAfterCallback["fail"])
					}
					bound := f.backend.bounds["fail"]
					if bound <= 0 || bound > executor.TerminalDrainBudget {
						t.Fatalf("fallback lost independent bounded deadline: %v", bound)
					}
					if !slices.Equal(f.backend.tokens, []string{f.lease.LeaseToken}) {
						t.Fatalf("fallback tokens=%v", f.backend.tokens)
					}
					wantPrefix := "WORKFLOW_FAILED: "
					if path == "factory" {
						wantPrefix = "ENGINE_CREATION_FAILED: "
					}
					if len(f.backend.reasons) != 1 || !strings.HasPrefix(f.backend.reasons[0], wantPrefix) || !strings.Contains(f.backend.reasons[0], cause.Error()) {
						t.Fatalf("fallback reasons=%v want prefix=%s and cause=%v", f.backend.reasons, wantPrefix, cause)
					}
					wantCommits := 1
					if delivery == "refused" {
						wantCommits = 0
					}
					if len(f.backend.committed) != wantCommits {
						t.Fatalf("committed reports=%v want count=%d", f.backend.committed, wantCommits)
					}
					if delivery == "accepted" {
						assertHandled(t, err)
						f.evidence(t, false, false)
					} else {
						assertTerminalError(t, err, "fail", reportCause)
						f.evidence(t, path == "workflow", true)
					}
				})
			}
		}
	})
	t.Run("typed_suppression", func(t *testing.T) {
		for _, path := range []string{"audit_recovery", "refused_complete", "unknown_complete", "ownership_loss"} {
			t.Run(path, func(t *testing.T) {
				f := newWorkflowContractFixture(t)
				cause := errors.New("suppression cause")
				switch path {
				case "audit_recovery":
					f.backend.auditErr = cause
				case "refused_complete", "unknown_complete":
					f.backend.reportErr["complete"] = cause
					f.backend.commitBeforeError = path == "unknown_complete"
				case "ownership_loss":
					f.engine.fn = func(ctx context.Context, _ executor.TaskLease) (gate.StageOutput, error) {
						h := ctx.Value(leaseHandleKey{}).(*LeaseHandle)
						h.Lose(executor.LeaseLossExpired, cause)
						return gate.StageOutput{}, h.LossError()
					}
				}
				err := f.loop(true, nil).runTask(context.Background(), f.lease)
				if path == "refused_complete" || path == "unknown_complete" {
					f.trace.wantReports(t, "complete")
					assertTerminalError(t, err, "complete", cause)
				} else {
					f.trace.wantReports(t)
					if path == "audit_recovery" {
						var recovery *executor.GateEvaluationRecoveryError
						if !errors.As(err, &recovery) || !errors.Is(err, cause) {
							t.Fatalf("audit recovery lost: %v", err)
						}
					} else if !errors.Is(err, executor.ErrLeaseLost) || !errors.Is(err, cause) {
						t.Fatalf("ownership loss lost: %v", err)
					}
				}
				f.evidence(t, true, true)
			})
		}
	})
	t.Run("single_report_rejects_continuation", func(t *testing.T) {
		f := newWorkflowContractFixture(t)
		h, d, cancel := preparedTestHandle(t, []executor.TerminalPayload{{Kind: executor.TerminalReportFail, Reason: "failed"}})
		source := guardTaskSource(f.backend, h)
		deadline, _ := d.Context().Deadline()
		if err := source.Fail(d.Context(), h.Binding().Lease.Token, "failed"); err != nil {
			t.Fatal(err)
		}
		if !h.outcome.Confirmed() || !h.CanCleanup() {
			t.Fatal("single report did not confirm cleanup authority")
		}
		cancel()
		event := executor.EscalationEvent{TaskID: "permit-task", Reason: "review"}
		if err := source.Escalate(d.Context(), h.Binding().Lease.Token, event); err == nil {
			t.Fatal("report continuation admitted")
		}
		f.trace.wantReports(t, "fail")
		if got, _ := d.Context().Deadline(); !got.Equal(deadline) || d.Context().Err() != nil {
			t.Fatalf("successor refreshed or canceled window: deadline=%v context=%v", got, d.Context().Err())
		}
	})
}
