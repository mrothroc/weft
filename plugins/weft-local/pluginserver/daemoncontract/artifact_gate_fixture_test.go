package daemoncontract_test

import (
	"bytes"
	"gopkg.in/yaml.v3"
)

// These legacy state/gate fixtures test lifecycle projection, not native-session
// authority. Their execution copy keeps the original canonical implementation
// route and omits artifact/execution metadata and independent review work. All
// lifecycle assertions remain; actual-stock pool controls bypass this helper and
// independent_design_dispatch_test.go exercises real authority and hooks.
func stateGateFixtureWorkflow(raw []byte) []byte {
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil {
		panic(err)
	}
	root := document.Content[0]
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == "transitions" {
			for _, edge := range root.Content[i+1].Content {
				if fixtureField(edge, "from").Value == "design_ready" {
					to := fixtureField(edge, "to")
					// Keep every state reachable for loader validation, while
					// selecting the original canonical route first in this fixture.
					var ordinary, continuation []*yaml.Node
					for _, target := range to.Content {
						if target.Value == "design_resume" {
							continuation = append(continuation, target)
						} else {
							ordinary = append(ordinary, target)
						}
					}
					to.Content = append(ordinary, continuation...)
				}
			}
		}
		if root.Content[i].Value == "gate_bindings" {
			bindings := root.Content[i+1]
			kept := bindings.Content[:0]
			for _, binding := range bindings.Content {
				edge := fixtureField(binding, "transition")
				if fixtureField(edge, "from").Value == "design_ready" && fixtureField(edge, "to").Value == "design_resume" {
					continue
				}
				kept = append(kept, binding)
			}
			bindings.Content = kept
		}
		if root.Content[i].Value != "states" {
			continue
		}
		for _, state := range root.Content[i+1].Content {
			fields := state.Content[:0]
			for j := 0; j < len(state.Content); j += 2 {
				if state.Content[j].Value == "outputs" || state.Content[j].Value == "artifact_hook" || state.Content[j].Value == "execution" || (state.Content[j].Value == "executor_action" && state.Content[j+1].Value == "design_review") {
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

func fixtureField(node *yaml.Node, key string) *yaml.Node {
	for i := 0; i < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	panic("missing fixture field " + key)
}
