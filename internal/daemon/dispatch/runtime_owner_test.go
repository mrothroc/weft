//go:build darwin || linux

package dispatch_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type ownerWitnessEngine struct {
	t      *testing.T
	layout runtimepath.Layout
	base   executor.RuntimeEngine
	calls  int
}

func (e *ownerWitnessEngine) Execute(ctx context.Context, lease executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.t.Helper()
	records, err := runtimepath.ReadOwners(e.layout)
	if err != nil {
		e.t.Fatal(err)
	}
	relative, err := filepath.Rel(e.layout.Root, filepath.Dir(ws.RootDir))
	if err != nil {
		e.t.Fatal(err)
	}
	found := false
	for _, view := range records {
		for _, target := range view.Record.Targets {
			if target.Kind == runtimepath.OwnerWorkspace && target.Path == filepath.ToSlash(relative) && view.Record.Owner.PID == os.Getpid() {
				found = true
			}
		}
	}
	if !found {
		e.t.Fatal("engine entered an unregistered ad hoc allocation")
	}
	e.calls++
	return e.base.Execute(ctx, lease, ws)
}

func TestAdhocWorkspaceOwnerBeforeEngine(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv(runtimepath.Env, "")
	_, engine, _, a, deps := adhoctest.New(t, false)
	layout, err := runtimepath.Current()
	if err != nil {
		t.Fatal(err)
	}
	witness := &ownerWitnessEngine{t: t, layout: layout, base: engine}
	a.EngineFactory = func(string) (executor.RuntimeEngine, error) { return witness, nil }
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), adhoctest.Input())
	if err != nil {
		t.Fatal(err)
	}
	if witness.calls != 1 || out.Result == nil {
		t.Fatalf("missing production execution: calls=%d result=%+v", witness.calls, out.Result)
	}
	records, err := runtimepath.ReadOwners(layout)
	if err != nil {
		t.Fatal(err)
	}
	for _, view := range records {
		for _, target := range view.Record.Targets {
			if target.Kind == runtimepath.OwnerWorkspace {
				t.Fatal("successful cleanup retained workspace registration")
			}
		}
	}
}
