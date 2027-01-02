//go:build unix

package dispatch_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestAdhocStartCommitPinsWorktree(t *testing.T) {
	checkAdhocStart(t, true)
}

func TestAdhocWithoutStartCommitUsesSourceHead(t *testing.T) {
	checkAdhocStart(t, false)
}

func checkAdhocStart(t *testing.T, pinned bool) {
	t.Helper()
	root, _, _, a, deps := adhoctest.New(t, false)
	in := adhoctest.Input()
	if pinned {
		in.StartCommit = adhoctest.Git(t, root, "rev-parse", "HEAD")
	}
	adhoctest.Git(t, root, "commit", "--allow-empty", "-qm", "advance source")
	want := in.StartCommit
	if !pinned {
		want = adhoctest.Git(t, root, "rev-parse", "HEAD")
	}
	witness := &startWitness{}
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return witness, nil }
	_, err := dispatch.NewService(deps).Dispatch(t.Context(), in)
	if witness.base != want || witness.head != want {
		t.Fatalf("base=%s initial HEAD=%s want %s (dispatch: %v)", witness.base, witness.head, want, err)
	}
}

// Stop at engine entry, before any stage can change HEAD.
type startWitness struct{ base, head string }

func (e *startWitness) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.base = ws.ManagedIdentity.BaseCommit
	head, err := executor.ResolveManagedSourceHead(ctx, ws.RootDir)
	if err != nil {
		return gate.StageOutput{}, err
	}
	e.head = head
	return adhoctest.FailedEngine{}.Execute(ctx, lease, ws)
}

type driftProvisioner struct {
	executor.LeaseWorkspaceProvisioner
	drift func(*executor.Workspace)
}

func (p driftProvisioner) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, anchor)
	return driftProvisioner{scoped, p.drift}, err
}

func (p driftProvisioner) Provision(ctx context.Context, opts executor.ProvisionOpts) (*executor.Workspace, error) {
	ws, err := p.LeaseWorkspaceProvisioner.Provision(ctx, opts)
	if err == nil {
		p.drift(ws)
	}
	return ws, err
}

func TestAdhocStartCommitMismatchRefusesBeforeEngine(t *testing.T) {
	for _, field := range []string{"base", "HEAD"} {
		t.Run(field, func(t *testing.T) {
			root, engine, _, a, deps := adhoctest.New(t, false)
			other := adhoctest.Git(t, root, "rev-parse", "HEAD")
			adhoctest.Git(t, root, "commit", "--allow-empty", "-qm", "agreed")
			in := adhoctest.Input()
			in.StartCommit = adhoctest.Git(t, root, "rev-parse", "HEAD")
			a.Provisioner = func(source string, layout runtimepath.Layout) (executor.Provisioner, error) {
				provider, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{PrivateStore: true, BaseDir: layout.Workspaces(), SourceRoot: source})
				if err != nil {
					return nil, err
				}
				return driftProvisioner{provider.(executor.LeaseWorkspaceProvisioner), func(ws *executor.Workspace) {
					if field == "base" {
						ws.ManagedIdentity.BaseCommit = other
					} else {
						adhoctest.Git(t, ws.RootDir, "reset", "--hard", other)
					}
				}}, nil
			}
			_, err := dispatch.NewService(deps).Dispatch(t.Context(), in)
			if len(engine.Roots()) != 0 {
				t.Fatal("engine started on mismatched worktree")
			}
			if err == nil || !strings.Contains(err.Error(), in.StartCommit) || !strings.Contains(err.Error(), other) {
				t.Fatalf("want refusal naming %s and %s, got %v", in.StartCommit, other, err)
			}
		})
	}
}
