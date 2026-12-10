package daemon

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"gopkg.in/yaml.v3"
)

// RemovedConfigKeyError refuses an obsolete daemon option by presence, even
// when its value is false, zero, empty or null. Callers must not rewrite it.
type RemovedConfigKeyError struct {
	Key  string
	Line int
}

func (e *RemovedConfigKeyError) RemovedKey() string { return e.Key }
func (e *RemovedConfigKeyError) Reason() string     { return "daemon_config_key_removed" }
func (e *RemovedConfigKeyError) Replacement() string {
	switch e.Key {
	case "gated_pipeline", "gate_names":
		return "workflow gates; for runs without a workflow use the ADR 0020 §6 roster"
	case "revision_budget":
		return "the run's single revision budget"
	case "project_root":
		return "the admitted command/runtime source root and managed workspace provisioning"
	}
	return ""
}
func (e *RemovedConfigKeyError) Error() string {
	return fmt.Sprintf("%s: daemon.yaml key %q at line %d was removed; use %s", e.Reason(), e.Key, e.Line, e.Replacement())
}

// validateConfigKeys inspects only effective root keys, including root merges.
// Unrelated nested extension objects do not become daemon configuration.
func validateConfigKeys(data []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("daemon config must contain exactly one YAML document")
	}
	if len(doc.Content) == 0 {
		return nil
	}
	removed := make(map[string]int)
	visiting := make(map[*yaml.Node]bool)
	var visit func(*yaml.Node) error
	visit = func(n *yaml.Node) error {
		if n == nil || visiting[n] {
			return errors.New("daemon config contains a cyclic root merge")
		}
		visiting[n] = true
		defer delete(visiting, n)
		switch n.Kind {
		case yaml.AliasNode:
			return visit(n.Alias)
		case yaml.SequenceNode:
			for _, item := range n.Content {
				if err := visit(item); err != nil {
					return err
				}
			}
			return nil
		case yaml.MappingNode:
			if len(n.Content)%2 != 0 {
				return errors.New("malformed daemon config mapping")
			}
			for i := 0; i < len(n.Content); i += 2 {
				key, value := n.Content[i], n.Content[i+1]
				if key.Tag == "!!merge" {
					if err := visit(value); err != nil {
						return err
					}
					continue
				}
				if key.Kind != yaml.ScalarNode || key.Tag != "!!str" {
					return errors.New("daemon config keys must be strings")
				}
				switch key.Value {
				case "gated_pipeline", "gate_names", "revision_budget", "project_root":
					if _, exists := removed[key.Value]; !exists {
						removed[key.Value] = key.Line
					}
				}
			}
			return nil
		default:
			return errors.New("daemon config root and merged values must be mappings")
		}
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return nil
	}
	if root.Kind != yaml.MappingNode && root.Kind != yaml.AliasNode {
		return errors.New("daemon config root must be a mapping")
	}
	if err := visit(root); err != nil {
		return err
	}
	// Fixed priority makes combined/merged/duplicate removed-key errors stable.
	for _, key := range []string{"gated_pipeline", "gate_names", "revision_budget", "project_root"} {
		if line, exists := removed[key]; exists {
			return &RemovedConfigKeyError{Key: key, Line: line}
		}
	}
	return nil
}
