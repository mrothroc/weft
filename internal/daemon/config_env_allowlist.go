package daemon

import (
	"encoding/json"
	"fmt"

	"gopkg.in/yaml.v3"

	"wefthq.dev/weft/internal/executor/engineenv"
)

func decodeEnvAllowlistYAML(node *yaml.Node) (*[]string, error) {
	if node.Kind == 0 {
		return nil, nil
	}
	if node.Kind == yaml.AliasNode {
		node = node.Alias
	}
	if node.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("env_allowlist must be a sequence of strings")
	}
	names := make([]string, 0, len(node.Content))
	for _, entry := range node.Content {
		if entry.Kind == yaml.AliasNode {
			entry = entry.Alias
		}
		if entry.Kind != yaml.ScalarNode || entry.Tag != "!!str" {
			return nil, fmt.Errorf("env_allowlist entries must be strings")
		}
		names = append(names, entry.Value)
	}
	if err := engineenv.ValidateAllowlist(names); err != nil {
		return nil, err
	}
	return &names, nil
}

// The legacy JSON fallback ignores unrelated parse errors. Mark invalid
// profiles so an explicit security setting cannot silently become defaults.
type executorEnvAllowlistError struct{ cause error }

func (e *executorEnvAllowlistError) Error() string { return e.cause.Error() }
func (e *executorEnvAllowlistError) Unwrap() error { return e.cause }

func (d *ExecutorDefinition) UnmarshalJSON(data []byte) error {
	type plain ExecutorDefinition
	var decoded plain
	fields := struct {
		*plain
		EnvAllowlist json.RawMessage `json:"env_allowlist"`
	}{plain: &decoded}
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if fields.EnvAllowlist != nil {
		var entries []*string
		if err := json.Unmarshal(fields.EnvAllowlist, &entries); err != nil || entries == nil {
			return &executorEnvAllowlistError{fmt.Errorf("env_allowlist must be an array of strings")}
		}
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry == nil {
				return &executorEnvAllowlistError{fmt.Errorf("env_allowlist entries must be strings")}
			}
			names = append(names, *entry)
		}
		if err := engineenv.ValidateAllowlist(names); err != nil {
			return &executorEnvAllowlistError{err}
		}
		decoded.EnvAllowlist = &names
	}
	*d = ExecutorDefinition(decoded)
	return nil
}
