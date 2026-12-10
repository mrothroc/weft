package runtimeinit

import (
	"io/fs"
	"strings"
	"testing"

	coreprocess "wefthq.dev/weft/core/process"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	sdlccontract "wefthq.dev/weft/sdlc-contract"
)

// This checks spelling across executable registries, not worker reachability.
// The worker has its own routing contract; see ADR 0010.
func TestWorkflowGateBindingsResolve(t *testing.T) {
	workflows, bindings := 0, 0
	contract := sdlccontract.FS()
	err := fs.WalkDir(contract, "workflows", func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".yaml") {
			return nil
		}
		workflows++
		data, err := fs.ReadFile(contract, path)
		if err != nil {
			return err
		}
		def, err := coreprocess.ParseProcessYAML(data)
		if err != nil {
			t.Fatalf("sdlc-contract/%s: %v", path, err)
		}
		registry := process.NewGateRegistry()
		if err := initRuntimeGates(registry, def.Name); err != nil {
			t.Fatalf("sdlc-contract/%s: initRuntimeGates: %v", path, err)
		}
		names := make(map[string]bool)
		for _, name := range registry.AvailableGatesForProcess(def.Name) {
			names[name] = true
		}
		for _, entry := range gatecatalog.Entries {
			names[entry.Name] = true
		}
		for _, binding := range def.GateBindings {
			bindings++
			if !names[binding.Gate] {
				t.Errorf("sdlc-contract/%s: binding %q on transition %s -> %s is absent from the process registry and gatecatalog", path, binding.Gate, binding.From, binding.To)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if workflows == 0 || bindings == 0 {
		t.Fatalf("degenerate workflow inventory: %d YAML files, %d bindings", workflows, bindings)
	}
	t.Logf("checked %d bindings in %d workflow files", bindings, workflows)
}
