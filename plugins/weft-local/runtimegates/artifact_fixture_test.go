package runtimegates_test

import (
	"bytes"
	"gopkg.in/yaml.v3"
	"reflect"
	"testing"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

// These fixtures measure prompt delivery and runtime gate behavior, without a
// storage owner or a task-authority attachment. Remove artifact publication and
// native execution metadata from their execution copy. Canonical prompt bytes and gates remain
// unchanged. The complete artifact workflow is exercised through RunOnce with
// the real authority and local hook in pluginserver/bridge_artifact_hooks_test.go.
func runtimeGateFixtureWorkflow(raw []byte) []byte {
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil {
		panic(err)
	}
	root := document.Content[0]
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value != "states" {
			continue
		}
		for _, state := range root.Content[i+1].Content {
			fields := state.Content[:0]
			for j := 0; j < len(state.Content); j += 2 {
				if state.Content[j].Value == "outputs" || state.Content[j].Value == "artifact_hook" || state.Content[j].Value == "execution" {
					continue
				}
				fields = append(fields, state.Content[j], state.Content[j+1])
			}
			state.Content = fields
		}
	}
	var result bytes.Buffer
	encoder := yaml.NewEncoder(&result)
	encoder.SetIndent(2)
	if err := encoder.Encode(&document); err != nil {
		panic(err)
	}
	return result.Bytes()
}
func TestRuntimeGateFixturePreservesCanonicalPromptsAndGates(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	raw := workflows.MustRead("software-engineering")
	canonical, err := process.ParseProcessYAML(raw)
	if err != nil {
		t.Fatal(err)
	}
	fixture, err := process.ParseProcessYAML(runtimeGateFixtureWorkflow(raw))
	if err != nil {
		t.Fatal(err)
	}
	for key, state := range canonical.States {
		state.Outputs = nil
		state.ArtifactHook = nil
		state.Execution = nil
		if !reflect.DeepEqual(state, fixture.States[key]) {
			t.Fatalf("fixture changed canonical state %s", key)
		}
	}
	if !reflect.DeepEqual(canonical.GateBindings, fixture.GateBindings) || !reflect.DeepEqual(canonical.Preconditions, fixture.Preconditions) {
		t.Fatal("fixture changed canonical gates")
	}
}

// Keep canonical prompt content but isolate its observation from subsequent work.
// Authority and multi-stage behavior are covered by the composed dispatch tests.
func singlePromptFixtureWorkflow(raw []byte, name string) []byte {
	def, err := process.ParseProcessYAML(raw)
	if err != nil {
		panic(err)
	}
	state := def.States[name]
	state.Execution = nil
	state.Outputs = nil
	state.ArtifactHook = nil
	state.Claimable = false
	state.ClaimTarget = ""
	state.EscalationState = ""
	state.EscalationHandler = ""
	result, err := yaml.Marshal(map[string]any{
		"process":     map[string]string{"name": def.Name, "version": def.Version},
		"initial":     name,
		"states":      []process.State{state, {Name: "prompt_done", Terminal: true, TerminalKind: process.TerminalKindSuccess}},
		"transitions": []map[string]any{{"from": name, "to": []string{"prompt_done"}}},
	})
	if err != nil {
		panic(err)
	}
	return result
}
