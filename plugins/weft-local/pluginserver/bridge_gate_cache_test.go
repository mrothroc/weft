//go:build linux || darwin

package pluginserver

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecache"
)

type cacheRunner struct {
	provider          gatecache.Provider
	workspace, common string
	unfinished        bool
}

func (r cacheRunner) RunLocal(ctx context.Context, name string, output gate.StageOutput) (*gate.GateResult, error) {
	if _, err := r.provider(ctx, r.workspace, r.common); err != nil {
		return nil, err
	}
	if r.unfinished {
		return (incompleteGateDrain{}).RunLocal(ctx, name, output)
	}
	return &gate.GateResult{Passed: true}, nil
}

func TestManagedGateHoldsCacheThroughDrain(t *testing.T) {
	source := t.TempDir()
	inputs := runtimepath.Inputs{Home: t.TempDir(), RuntimeDir: filepath.Join(t.TempDir(), "runtime")}
	layout, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(layout.Root, 0700); err != nil {
		t.Fatal(err)
	}
	input := worker.WorkflowGateInput{WorkspaceManaged: true, WorkspaceSnapshot: &executor.WorkspaceGateSnapshot{Managed: true}}
	runner := cacheRunner{provider: gatecache.New(inputs, source), workspace: t.TempDir(), common: filepath.Join(source, ".git")}
	for _, unfinished := range []bool{false, true} {
		runner.unfinished = unfinished
		g := runtimeGateAdapter{name: "verification", runner: runner}
		result, err := g.Check(t.Context(), gate.StageOutput{Data: input})
		if (err != nil) != unfinished || result.Passed == unfinished {
			t.Fatalf("unfinished=%v: %+v %v", unfinished, result, err)
		}
		markers, err := filepath.Glob(filepath.Join(layout.HostGoCache(), "use-*"))
		if err != nil || len(markers) > 1 || (len(markers) == 1) != unfinished {
			t.Fatalf("unfinished=%v: %v %v", unfinished, markers, err)
		}
	}
}
