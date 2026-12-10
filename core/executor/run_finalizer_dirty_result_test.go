package executor

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type dirtyResultProvisioner struct {
	reportTestProvisioner
	disposition string
}

func (p *dirtyResultProvisioner) RecordWorkspaceDisposition(_ context.Context, _ *Workspace, value string) error {
	p.disposition = value
	return nil
}

func TestRunFinalizerDirtyResultSettlement(t *testing.T) {
	for _, name := range []string{"accepted", "refused", "missing-drain", "unknown-drain", "mixed-drain", "not-started", "wrong-binding", "task-backed", "pool", "loss", "other-capture", "mixed-cause", "audit"} {
		t.Run(name, func(t *testing.T) {
			lease := newTestLease()
			lease.TaskID = ""
			lease.LeaseGeneration = "1"
			ref := LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
			lease.Run = RunBinding{RunID: "dirty-result-run", Placement: "adhoc", Attempt: 1, DispatchedAt: time.Now().UTC(), Lease: ref}
			if name == "pool" {
				lease.Run.Placement = "pool"
			}
			if name == "task-backed" {
				lease.TaskID = "task"
			}
			binding := LeaseBinding{Run: lease.Run, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: ref}
			ctx := WithLeaseBinding(t.Context(), binding)
			root := t.TempDir()
			p := &dirtyResultProvisioner{reportTestProvisioner: reportTestProvisioner{root: root}}
			source := &reportTestSource{}
			refused := errors.New("fail report refused")
			if name == "refused" {
				source.failErr = refused
			}
			admission := terminalAdmissionFunc(func(ctx context.Context, _ PreparedOutcome, _ time.Time) (TerminalDelivery, error) {
				return &finalizerTestDelivery{ctx: ctx, publish: func(error) {}}, nil
			})
			f := NewRunFinalizer(ctx, RunFinalizerConfig{Lease: lease, Source: source, Admission: admission, Provisioner: p})
			f.SetWorkspace(&Workspace{RootDir: root, ManagedIdentity: &ManagedWorkspaceIdentity{RunID: binding.Run.RunID, Lease: ref}})
			if name != "missing-drain" {
				if err := f.processDrain.Register(ctx, "launch"); err != nil {
					t.Fatal(err)
				}
				proof := execproc.ProcessEvidence{Nonce: "launch", Joined: name != "not-started", NotStarted: name == "not-started", DrainKnown: name != "unknown-drain"}
				if err := f.processDrain.Finished(ctx, proof); err != nil {
					t.Fatal(err)
				}
			}
			if name == "mixed-drain" {
				if err := f.processDrain.Register(ctx, "unproven-launch"); err != nil {
					t.Fatal(err)
				}
				if err := f.processDrain.Finished(ctx, execproc.ProcessEvidence{Nonce: "unproven-launch", Joined: true}); err != nil {
					t.Fatal(err)
				}
				drain := f.processDrain.Snapshot()
				t.Logf("aggregate drain state = %q across %d launches", drain.State, len(drain.Evidence))
				if drain.State != "unknown" || len(drain.Evidence) != 2 {
					t.Fatalf("expected an unknown aggregate for two launches, got %+v", drain)
				}
			}
			if name == "wrong-binding" {
				binding.Run.RunID = "other"
				ctx = WithLeaseBinding(ctx, binding)
			}
			if name == "loss" {
				f.owner.ObserveLoss(&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}, false)
			}
			var cause error = &WorkspaceResultRecoveryError{RootDir: root, Err: errWorkspaceResultUncommitted}
			switch name {
			case "other-capture":
				cause = &WorkspaceResultRecoveryError{RootDir: root, Err: errors.New("git identity changed")}
			case "mixed-cause":
				cause = errors.Join(cause, errors.New("another barrier"))
			case "audit":
				cause = &GateEvaluationRecoveryError{Err: errors.New("audit not acknowledged")}
			}
			err := f.FinishRun(ctx, cause)
			wantDisposition := WorktreeRecoveryUnsettled
			switch name {
			case "accepted":
				var handled *HandledRunError
				if !errors.As(err, &handled) || handled.Reason != WorkspaceResultUncommittedReason || !f.Receipt().Confirmed {
					t.Fatalf("expected confirmed dirty-result Fail, receipt=%+v err=%v", f.Receipt(), err)
				}
				wantDisposition = WorktreeInspectionOnly
			case "refused":
				var reportErr *TerminalReportError
				if !errors.As(err, &reportErr) || !errors.Is(err, refused) || f.Receipt().Confirmed {
					t.Fatalf("refused Fail lost its cause: receipt=%+v err=%v", f.Receipt(), err)
				}
			default:
				if !errors.Is(err, cause) || len(source.calls) != 0 {
					t.Fatalf("expected held recovery, calls=%v err=%v", source.calls, err)
				}
			}
			if (name == "accepted" || name == "refused") &&
				(!reflect.DeepEqual(source.calls, []string{"fail"}) || source.failReason != WorkspaceResultUncommittedReason) {
				t.Fatalf("reports=%v reason=%q", source.calls, source.failReason)
			}
			if p.cleaned || p.disposition != wantDisposition {
				t.Fatalf("dirty tree was not retained: cleanup=%t disposition=%s, want %s", p.cleaned, p.disposition, wantDisposition)
			}
		})
	}
}
