package verification

import (
	"fmt"
	"regexp"
	"slices"

	"gopkg.in/yaml.v3"
)

// Environment contains only public requirements. Tool versions are exact.
type Environment struct {
	Required []string
	Tools    map[string]string
	Image    string
}

// EnvironmentError reports an environment prerequisite refusal. Code is empty
// for every kind except tool_unverifiable, where it names the exact check that
// refused; it is appended to the message so the violation and any log line are
// self-describing.
type EnvironmentError struct{ Kind, Item, Code string }

func (e *EnvironmentError) Error() string {
	if e.Code == "" {
		return e.Kind + ": " + e.Item
	}
	return e.Kind + ": " + e.Item + " (" + e.Code + ")"
}
func (e *EnvironmentError) VerificationReason() (string, string) { return e.Kind, e.Item }

var (
	toolName = regexp.MustCompile("^[a-z][a-z0-9_-]{0,31}$")
	imageRef = regexp.MustCompile(`^([a-z0-9]+([._-][a-z0-9]+)*(:[0-9]+)?/)?([a-z0-9]+([._-][a-z0-9]+)*/)*[a-z0-9]+([._-][a-z0-9]+)*(:[A-Za-z0-9_][A-Za-z0-9_.-]*|@sha256:[0-9a-f]{64})?$`)
)

func hasEnvironment(block *yaml.Node) bool {
	if block == nil || block.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i < len(block.Content); i += 2 {
		if block.Content[i].Value == "environment" {
			return true
		}
	}
	return false
}

func yamlString(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == "!!str" }

func parseEnvironment(path string, n *yaml.Node) (*Environment, error) {
	invalid := func(field string, index int) error {
		return commandSchemaError(path, fmt.Sprintf("%s%s[%d]", environmentKey, field, index), "invalid or duplicate requirement")
	}
	if n.Kind != yaml.MappingNode || n.Tag != "!!map" || len(n.Content) == 0 {
		return nil, commandSchemaError(path, environmentKey, "expected a nonempty mapping")
	}
	e := &Environment{}
	seen := map[string]bool{}
	for i := 0; i < len(n.Content); i += 2 {
		key, value := n.Content[i], n.Content[i+1]
		if !yamlString(key) || seen[key.Value] {
			return nil, invalid("", i/2)
		}
		seen[key.Value] = true
		switch key.Value {
		case "required":
			if value.Kind != yaml.SequenceNode || value.Tag != "!!seq" || len(value.Content) == 0 {
				return nil, invalid("", i/2)
			}
			for j, name := range value.Content {
				if !yamlString(name) || !slices.Contains(declaredImports, name.Value) || slices.Contains(e.Required, name.Value) {
					return nil, invalid(".required", j)
				}
				e.Required = append(e.Required, name.Value)
			}
			slices.Sort(e.Required)
		case "tools":
			if value.Kind != yaml.MappingNode || value.Tag != "!!map" || len(value.Content) == 0 {
				return nil, invalid("", i/2)
			}
			e.Tools = map[string]string{}
			for j := 0; j < len(value.Content); j += 2 {
				name, pin := value.Content[j], value.Content[j+1]
				if !yamlString(name) || !toolName.MatchString(name.Value) || e.Tools[name.Value] != "" {
					return nil, invalid(".tools", j/2)
				}
				probe, ok := toolProbes[name.Value]
				if !ok {
					return nil, &EnvironmentError{Kind: "unsupported_tool", Item: name.Value}
				}
				if pin.Tag != "!!map" || !singleYAMLField(pin, "exact") || !yamlString(pin.Content[1]) || !probe.validVersion(pin.Content[1].Value) {
					return nil, invalid(".tools", j/2)
				}
				e.Tools[name.Value] = pin.Content[1].Value
			}
		case "image":
			if !yamlString(value) || len(value.Value) > 160 || !imageRef.MatchString(value.Value) {
				return nil, invalid(".image", 0)
			}
			e.Image = value.Value
		default:
			return nil, invalid("", i/2)
		}
	}
	return e, nil
}
