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

type dispositionProvisioner struct {
	root           string
	opts           ProvisionOpts
	provisionErr   error
	dispositions   []string
	dispositionErr error
}

func (p *dispositionProvisioner) Provision(_ context.Context, opts ProvisionOpts) (*Workspace, error) {
	p.opts = opts
	return &Workspace{RootDir: p.root, TaskID: opts.TaskID}, p.provisionErr
}
func (p *dispositionProvisioner) Cleanup(_ context.Context, ws *Workspace) error {
	return os.RemoveAll(ws.RootDir)
}
func (p *dispositionProvisioner) RecordWorkspaceDisposition(_ context.Context, _ *Workspace, disposition string) error {
	p.dispositions = append(p.dispositions, disposition)
	return p.dispositionErr
}

func TestRuntimeLeaseCarriageAndPreservingDisposition(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, reason := range []string{EscalationReasonBudgetExhausted, EscalationReasonHumanReviewRequest} {
		t.Run(reason, func(t *testing.T) {
			p := &dispositionProvisioner{root: t.TempDir()}
			lease := newTestLease()
			lease.Run.RunID = "fixture-run"
			lease.LeaseGeneration = "opaque-generation"
			lease.Contract.RevisionBudget = 0
			result := gate.RunResult{Accepted: false, Violations: []gate.Violation{{Type: "correctness"}}}
			if reason == EscalationReasonHumanReviewRequest {
				result.Annotations = []any{stubEscalationPolicy{question: "Which result?"}}
			}
			rt := NewRunnerRuntime(lease, p, &stubEngine{}, &stubGateRunner{results: []gate.RunResult{result}}, &optionRecordingTaskSource{})
			if reason == EscalationReasonHumanReviewRequest {
				rt.SetEscalationClassifier(stubEscalationClassifier{})
			}
			err := rt.Run(context.Background())
			var handled *HandledRunError
			if !errors.As(err, &handled) || handled.Reason != reason {
				t.Fatalf("Run=%v", err)
			}
			field := reflect.ValueOf(p.opts).FieldByName("Lease")
			if !field.IsValid() || field.Interface() != (LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}) {
				t.Fatal("provisioning did not carry the captured lease reference")
			}
			if len(p.dispositions) == 0 || p.dispositions[len(p.dispositions)-1] != WorktreeInspectionOnly {
				t.Fatalf("preserving disposition=%v", p.dispositions)
			}
			if _, err := os.Stat(p.root); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRuntimePartialAllocationCleanupAndLoss(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, lost := range []bool{false, true} {
		name := "ordinary"
		if lost {
			name = "lost"
		}
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "allocation")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			p := &dispositionProvisioner{root: root, provisionErr: errors.New("add failed")}
			ctx := context.Background()
			rt := NewRunnerRuntime(newTestLease(), p, &stubEngine{}, &stubGateRunner{}, &optionRecordingTaskSource{})
			if lost {
				ctx = WithLeaseLossGuard(ctx, capturedLossGuard{&LeaseLostError{Loss: LeaseLoss{Reason: LeaseLossExpired}}})
				rt.workspace = &Workspace{RootDir: root}
				rt.ensureFinalizer(ctx)
				_ = rt.finalizer.Stop(ctx, nil)
			} else {
				if err := rt.Run(ctx); err == nil {
					t.Fatal("expected handled failure")
				}
			}
			_, err := os.Stat(root)
			if lost && err != nil {
				t.Fatalf("loser deleted allocation: %v", err)
			}
			if !lost && !os.IsNotExist(err) {
				t.Fatalf("never-published allocation survived cleanup: %v", err)
			}
		})
	}
}

func TestBoundManagedWorkspaceRejectsEmptyRunBeforeAllocation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, repo, base := managedWorktreeFixture(t)
	ref := LeaseRef{Token: "token", Generation: "generation"}
	p, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base, Lease: &ManagedWorktreeLease{Ref: LeaseRef{Token: "token", Generation: "generation"}, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
	if err != nil {
		t.Fatal(err)
	}
	ws, err := p.Provision(context.Background(), ProvisionOpts{TaskID: "task", RepoURL: repo, Lease: ref})
	if err == nil || ws != nil {
		t.Fatalf("empty run allocation=%v,%v", ws, err)
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatalf("empty run created managed base: %v", err)
	}
}

func TestWorkspaceRecoveryHoldsCannotBeWeakened(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"checkpoint-unconfirmed", "terminal-unconfirmed", "explicit-hold", "write-failure"} {
		t.Run(name, func(t *testing.T) {
			p := &dispositionProvisioner{root: t.TempDir()}
			ws := &Workspace{RootDir: p.root}
			state := NewWorkspaceRecoveryState(false)
			if name != "terminal-unconfirmed" {
				state.TerminalConfirmed()
			}
			if name == "checkpoint-unconfirmed" {
				state.CheckpointRemoved(false)
			}
			if name == "explicit-hold" {
				if err := state.Hold(context.Background(), p, ws); err != nil {
					t.Fatal(err)
				}
			}
			if name == "write-failure" {
				p.dispositionErr = errors.New("disk unavailable")
			}
			allowed, err := state.PrepareCleanup(context.Background(), p, ws)
			if name == "write-failure" {
				var recovery *GateEvaluationRecoveryError
				if !errors.As(err, &recovery) {
					t.Fatalf("write failure=%v", err)
				}
			} else if allowed || err != nil {
				t.Fatalf("hold allowed cleanup: %v,%v", allowed, err)
			}
			if name != "write-failure" {
				if err := state.PreserveInspection(context.Background(), p, ws); err != nil {
					t.Fatal(err)
				}
				if p.dispositions[len(p.dispositions)-1] != WorktreeRecoveryUnsettled {
					t.Fatalf("hold weakened: %v", p.dispositions)
				}
			}
			if _, err := os.Stat(p.root); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestManagedRunnerRecoveryEvidence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, name := range []string{"completed", "terminal-refused", "checkpoint-delete-failed", "cleanup-retry"} {
		t.Run(name, func(t *testing.T) {
			_, repo, base := managedWorktreeFixture(t)
			lease := newTestLease()
			lease.Run.RunID = "fixture-run"
			lease.Contract.RepoURL = repo
			lease.Contract.Branch = ""
			lease.Contract.WorkspaceMode = "worktree"
			lease.LeaseGeneration = "opaque-generation"
			prov, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base, Lease: &ManagedWorktreeLease{Ref: LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC()}})
			if err != nil {
				t.Fatal(err)
			}
			source := &optionRecordingTaskSource{}
			if name == "terminal-refused" {
				source.completeErr = errors.New("report not acknowledged")
			}
			store := newMockCheckpointStore()
			if name == "checkpoint-delete-failed" {
				store.deleteErr = errors.New("checkpoint removal not acknowledged")
			}
			engine := &stubEngine{}
			gates := &stubGateRunner{results: []gate.RunResult{{Accepted: true}}}
			rt := NewRunnerRuntime(lease, prov, engine, gates, source)
			rt.SetCheckpointStore(store)
			if name == "cleanup-retry" {
				rt.OnTransition(func(_, to RunnerState) {
					if to == StateAccept {
						worktreeCharacterizationGit(t, repo, "worktree", "lock", "--", rt.workspace.RootDir)
					}
				})
			}
			err = rt.Run(withEffectFixtureGrant(context.Background(), lease))
			if name == "terminal-refused" {
				var refused *TerminalReportError
				if !errors.As(err, &refused) {
					t.Fatalf("Run=%v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			paths, globErr := filepath.Glob(filepath.Join(base, "*", "*", "record.json"))
			if globErr != nil {
				t.Fatal(globErr)
			}
			if name == "completed" {
				if len(paths) != 0 {
					t.Fatalf("completed record survived: %v", paths)
				}
				return
			}
			if len(paths) != 1 {
				t.Fatalf("retained records=%v", paths)
			}
			record, err := readWorktreeRecord(paths[0])
			if err != nil {
				t.Fatal(err)
			}
			want := WorktreeRecoveryUnsettled
			if name == "cleanup-retry" {
				want = WorktreeCleanupReady
			}
			if record.RecoveryDisposition != want {
				t.Fatalf("recovery evidence=%s, want %s", record.RecoveryDisposition, want)
			}
			if _, err := os.Stat(record.RootDir); err != nil {
				t.Fatalf("retained root missing: %v", err)
			}
		})
	}
}

func TestWorkspaceInspectionHoldSurvivesLaterTerminalConfirmation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	p := &dispositionProvisioner{root: t.TempDir()}
	ws := &Workspace{RootDir: p.root}
	state := NewWorkspaceRecoveryState(false)
	state.TerminalConfirmed()
	if err := state.PreserveInspection(context.Background(), p, ws); err != nil {
		t.Fatal(err)
	}
	state.TerminalConfirmed()
	allowed, err := state.PrepareCleanup(context.Background(), p, ws)
	if allowed || err != nil || p.dispositions[len(p.dispositions)-1] != WorktreeInspectionOnly {
		t.Fatalf("inspection hold weakened: allowed=%v err=%v dispositions=%v", allowed, err, p.dispositions)
	}
}

func TestWorkspaceRecoveryStateNilReceiver(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var state *WorkspaceRecoveryState
	for _, method := range []string{"pending", "removed", "terminal", "inspection", "hold", "preserve", "cleanup"} {
		t.Run(method, func(t *testing.T) {
			defer func() {
				if v := recover(); v != nil {
					t.Errorf("nil receiver panicked: %v", v)
				}
			}()
			p := &dispositionProvisioner{root: t.TempDir()}
			ws := &Workspace{RootDir: p.root}
			var err error
			switch method {
			case "pending":
				state.CheckpointPending()
			case "removed":
				state.CheckpointRemoved(true)
			case "terminal":
				state.TerminalConfirmed()
			case "inspection":
				state.InspectionConfirmed()
			case "hold":
				err = state.Hold(context.Background(), p, ws)
			case "preserve":
				err = state.PreserveInspection(context.Background(), p, ws)
			case "cleanup":
				var allowed bool
				allowed, err = state.PrepareCleanup(context.Background(), p, ws)
				if allowed {
					t.Error("unknown state allowed cleanup")
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, value := range p.dispositions {
				if value != WorktreeRecoveryUnsettled {
					t.Fatalf("nil state granted disposition %s", value)
				}
			}
		})
	}
}
