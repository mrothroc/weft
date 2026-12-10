package plugin

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/jsonstrict"
)

// DelegatedGateMethod authorizes scoped delivery for exact gate names only.
type DelegatedGateMethod struct {
	Method string   `yaml:"method" json:"method"`
	Gates  []string `yaml:"gates" json:"gates"`
}

var delegatedGateName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// ValidateDelegatedGateMethods validates the opt-in independently of component
// routing and of the gate inventory used to select an evaluator.
func ValidateDelegatedGateMethods(components ComponentMap, transport string) error {
	for _, name := range components.Names() {
		component := components.Get(name)
		if component == nil || component.DelegatedGateMethods == nil {
			continue
		}
		if transport != "stdio" {
			return fmt.Errorf("components.%s.delegated_gate_methods requires stdio transport", name)
		}
		if len(component.DelegatedGateMethods) == 0 {
			return fmt.Errorf("components.%s.delegated_gate_methods must be nonempty", name)
		}
		methods := map[string]bool{}
		for _, entry := range component.DelegatedGateMethods {
			if !actionPattern.MatchString(entry.Method) || methods[entry.Method] || len(entry.Gates) == 0 {
				return fmt.Errorf("components.%s.delegated_gate_methods requires unique methods with nonempty gate lists", name)
			}
			methods[entry.Method] = true
			gates := map[string]bool{}
			for _, gate := range entry.Gates {
				if !delegatedGateName.MatchString(gate) || gates[gate] {
					return fmt.Errorf("components.%s.delegated_gate_methods requires unique exact gate names", name)
				}
				gates[gate] = true
			}
		}
	}
	return nil
}

// Keep legacy component keys permissive while requiring exact spelling and
// closed entries for the authority declaration.
func (c *Component) UnmarshalJSON(data []byte) error {
	type component Component
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	const key = "delegated_gate_methods"
	for name := range fields {
		if !strings.EqualFold(name, key) {
			continue
		}
		if name != key {
			return fmt.Errorf("invalid delegated_gate_methods declaration")
		}
		exact, err := jsonstrict.Object(data, []string{key})
		if err != nil {
			return fmt.Errorf("invalid delegated_gate_methods declaration")
		}
		var methods []DelegatedGateMethod
		if err := jsonstrict.Decode(exact[key], &methods); err != nil || methods == nil {
			return fmt.Errorf("invalid delegated_gate_methods declaration")
		}
	}
	return json.Unmarshal(data, (*component)(c))
}

func (c *Component) UnmarshalYAML(node *yaml.Node) error {
	type component Component
	const key = "delegated_gate_methods"
	if node.Kind == yaml.MappingNode {
		for i := 0; i+1 < len(node.Content); i += 2 {
			name := node.Content[i].Value
			if !strings.EqualFold(name, key) {
				continue
			}
			if name != key {
				return fmt.Errorf("invalid delegated_gate_methods declaration")
			}
			entries := node.Content[i+1]
			if entries.Kind != yaml.SequenceNode {
				return fmt.Errorf("delegated_gate_methods must be a list")
			}
			for _, entry := range entries.Content {
				if entry.Kind != yaml.MappingNode {
					return fmt.Errorf("delegated_gate_methods entries must be mappings")
				}
				for j := 0; j+1 < len(entry.Content); j += 2 {
					switch entry.Content[j].Value {
					case "method", "gates":
					default:
						return fmt.Errorf("invalid delegated_gate_methods entry field")
					}
				}
			}
		}
	}
	return node.Decode((*component)(c))
}
