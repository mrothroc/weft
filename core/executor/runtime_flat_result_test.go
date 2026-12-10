package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
)

// This forwarding fixture preserves managed capabilities and records actual
// cleanup attempts. Allocations and validation use the production provider.
type flatProbeProvisioner struct {
	LeaseWorkspaceProvisioner
	allocated      *Workspace
	afterProvision func(*Workspace) *Workspace
	cleanupCalls   int
}

func (p *flatProbeProvisioner) Provision(ctx context.Context, opts ProvisionOpts) (*Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	if err != nil {
		return ws, err
	}
	p.allocated = ws
	if p.afterProvision != nil {
		return p.afterProvision(ws), nil
	}
	return ws, nil
}
func (p *flatProbeProvisioner) Cleanup(ctx context.Context, ws *Workspace) error {
	p.cleanupCalls++
	return p.LeaseWorkspaceProvisioner.Cleanup(ctx, ws)
}

type flatProbeSource struct {
	results            []RunResult
	fails, escalations int
	failReasons        []string
}

func (*flatProbeSource) AckTask(context.Context, string) error               { return nil }
func (*flatProbeSource) Progress(context.Context, string, int, string) error { return nil }
func (s *flatProbeSource) Complete(_ context.Context, _ string, r RunResult) error {
	s.results = append(s.results, r)
	return nil
}
func (s *flatProbeSource) Fail(_ context.Context, _ string, reason string) error {
	s.fails++
	s.failReasons = append(s.failReasons, reason)
	return nil
}
func (s *flatProbeSource) Escalate(context.Context, string, EscalationEvent) error {
	s.escalations++
	return nil
}
func (*flatProbeSource) RecordGateEvaluation(context.Context, GateEvaluationRecord) error { return nil }

type flatProbeEngine struct {
	calls int
	run   func(*Workspace, int) (gate.StageOutput, error)
}

func (e *flatProbeEngine) Execute(_ context.Context, _ TaskLease, ws *Workspace) (gate.StageOutput, error) {
	e.calls++
	return e.run(ws, e.calls)
}

type flatProbeGates struct {
	run func() (*gate.RunResult, error)
}

func (g flatProbeGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return g.run()
}

type flatProbeCheckpoints struct{ saves, deletes int }

func (s *flatProbeCheckpoints) SaveCheckpoint(context.Context, GateCheckpoint) error {
	s.saves++
	return nil
}
func (*flatProbeCheckpoints) LoadCheckpoint(context.Context, string) (*GateCheckpoint, error) {
	return nil, errors.New("fixture checkpoint absent")
}
func (s *flatProbeCheckpoints) DeleteCheckpoint(context.Context, string) error {
	s.deletes++
	return nil
}
func (*flatProbeCheckpoints) ListCheckpoints(context.Context) ([]GateCheckpoint, error) {
	return nil, nil
}

func newFlatManagedProbe(t *testing.T) (TaskLease, *flatProbeProvisioner, *flatProbeSource, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	p, repo, _ := managedWorktreeFixture(t)
	ref := managedTestLease().Ref
	lease := TaskLease{TaskID: "flat-probe", LeaseToken: ref.Token, LeaseGeneration: ref.Generation, RequiredEngine: "fixture", TaskSpec: []byte(`{}`), Contract: TaskContract{RepoURL: repo, GateNames: []string{"inspect"}, RevisionBudget: 1}, Run: RunBinding{RunID: "flat-probe-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool", Lease: ref}}
	provider := &flatProbeProvisioner{LeaseWorkspaceProvisioner: p.(LeaseWorkspaceProvisioner)}
	t.Cleanup(func() {
		if provider.allocated != nil {
			_ = p.Cleanup(context.Background(), provider.allocated)
		}
	})
	return lease, provider, &flatProbeSource{}, repo
}
func flatProbeAccept() (*gate.RunResult, error) { return &gate.RunResult{Accepted: true}, nil }

func TestRunnerRuntimeFlatResultReference(t *testing.T) {
	lease, p, source, repo := newFlatManagedProbe(t)
	sourceHead := worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD")
	var expected WorkspaceResultRef
	engine := &flatProbeEngine{run: func(ws *Workspace, _ int) (gate.StageOutput, error) {
		managedCommit(t, ws.RootDir, "flat-delivery")
		expected = WorkspaceResultRef{RepositoryCommonDir: ws.ManagedIdentity.RepositoryCommonDir, Branch: ws.ManagedIdentity.Branch, BaseCommit: ws.ManagedIdentity.BaseCommit, HeadCommit: worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")}
		return gate.StageOutput{Data: "flat delivery"}, nil
	}}
	rt := NewRunnerRuntime(lease, p, engine, flatProbeGates{flatProbeAccept}, source)
	err := rt.Run(withEffectFixtureGrant(t.Context(), lease))
	if len(source.results) != 1 || source.results[0].WorkspaceResultRef == nil {
		t.Fatalf("flat Complete omitted workspace result reference: completes=%d engine=%d err=%v", len(source.results), engine.calls, err)
	}
	if err != nil || source.fails != 0 || source.escalations != 0 {
		t.Fatalf("healthy flat result failed: err=%v fails=%d escalations=%d", err, source.fails, source.escalations)
	}
	if source.results[0].FleetResult != nil {
		t.Fatalf("local managed result claimed fleet publication: %+v", source.results[0].FleetResult)
	}
	if got := *source.results[0].WorkspaceResultRef; got != expected {
		t.Fatalf("flat result reference=%+v want=%+v", got, expected)
	}
	if err := ValidateWorkspaceResultRef(t.Context(), source.results[0].WorkspaceResultRef); err != nil {
		t.Fatalf("flat result lost reachability after cleanup: %v", err)
	}
	if got := worktreeCharacterizationGit(t, repo, "show", expected.HeadCommit+":flat-delivery"); got != "flat-delivery" {
		t.Fatalf("retained result content=%q", got)
	}
	if _, err := os.Stat(p.allocated.RootDir); !os.IsNotExist(err) {
		t.Fatalf("healthy confirmed worktree not cleaned: %v", err)
	}
	if got := worktreeCharacterizationGit(t, repo, "rev-parse", "HEAD"); got != sourceHead {
		t.Fatalf("source checkout changed: %s", got)
	}
}

func TestRunnerRuntimeFlatResultCaptureRefusal(t *testing.T) {
	for _, fault := range []string{"dirty_tracked", "dirty_untracked", "branch_missing", "head_unreachable"} {
		t.Run(fault, func(t *testing.T) {
			lease, p, source, repo := newFlatManagedProbe(t)
			engine := &flatProbeEngine{run: func(ws *Workspace, _ int) (gate.StageOutput, error) {
				managedCommit(t, ws.RootDir, "flat-delivery")
				return gate.StageOutput{Data: "result"}, nil
			}}
			gates := flatProbeGates{run: func() (*gate.RunResult, error) {
				// Inject only after evaluation, at the accepted gate's return boundary.
				ws := p.allocated
				branch := ws.ManagedIdentity.Branch
				head := worktreeCharacterizationGit(t, ws.RootDir, "rev-parse", "HEAD")
				switch fault {
				case "dirty_tracked", "dirty_untracked":
					name := "flat-delivery"
					if fault == "dirty_untracked" {
						name = "untracked-result"
					}
					if err := os.WriteFile(filepath.Join(ws.RootDir, name), []byte("uncommitted result"), 0600); err != nil {
						t.Fatal(err)
					}
				case "branch_missing":
					worktreeCharacterizationGit(t, repo, "update-ref", "-d", branch)
					t.Cleanup(func() { worktreeCharacterizationGit(t, repo, "update-ref", branch, head) })
				case "head_unreachable":
					path := filepath.Join(ws.ManagedIdentity.RepositoryCommonDir, filepath.FromSlash(branch))
					if err := os.WriteFile(path, []byte(strings.Repeat("1", len(head))+"\n"), 0600); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { worktreeCharacterizationGit(t, repo, "update-ref", branch, head) })
				}
				return flatProbeAccept()
			}}
			checkpoints := &flatProbeCheckpoints{}
			rt := NewRunnerRuntime(lease, p, engine, gates, source)
			rt.SetCheckpointStore(checkpoints)
			err := rt.Run(withEffectFixtureGrant(t.Context(), lease))
			var recovery *WorkspaceResultRecoveryError
			if len(source.results) != 0 || !errors.As(err, &recovery) {
				t.Errorf("flat terminal capture did not refuse %s: completes=%d typed_recovery=%t err=%v", fault, len(source.results), errors.As(err, &recovery), err)
			}
			if source.fails != 0 || source.escalations != 0 {
				t.Errorf("capture recovery triggered fallback: fails=%d escalations=%d", source.fails, source.escalations)
			}
			if checkpoints.deletes != 0 || p.cleanupCalls != 0 {
				t.Errorf("capture recovery crossed retention barrier: deletes=%d cleanup_attempts=%d", checkpoints.deletes, p.cleanupCalls)
			}
			if _, err := os.Stat(p.allocated.RootDir); err != nil {
				t.Errorf("capture recovery lost allocated workspace: %v", err)
			}
		})
	}
}
