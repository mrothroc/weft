package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"path/filepath"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/process"
)

// Decode the outer member explicitly: null is malformed, not legacy omission.
func (g *BundleGate) UnmarshalJSON(raw []byte) error {
	type plain BundleGate
	fields, err := jsonstrict.Object(raw, []string{"evaluation_timeout", "validate_evaluation_policy"})
	if err != nil {
		return err
	}
	if v, ok := fields["evaluation_timeout"]; ok && (string(v) == "null" || string(v) == `""`) {
		return fmt.Errorf("evaluation_timeout requires a positive duration")
	}
	if string(fields["validate_evaluation_policy"]) == "null" {
		return fmt.Errorf("validate_evaluation_policy must be boolean")
	}
	if value, ok := fields["worker_context"]; ok && bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return fmt.Errorf("worker_context must be an object")
	}
	var decoded plain
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return err
	}
	*g = BundleGate(decoded)
	return nil
}
func (g *BundleGate) UnmarshalYAML(node *yaml.Node) error {
	type plain BundleGate
	if node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			key, value := node.Content[i].Value, node.Content[i+1]
			if key == "evaluation_timeout" && (value.Tag != "!!str" || value.Value == "") {
				return fmt.Errorf("evaluation_timeout requires a positive duration string")
			}
			if key == "validate_evaluation_policy" && value.Tag != "!!bool" {
				return fmt.Errorf("validate_evaluation_policy must be boolean")
			}
			if node.Content[i].Value == "worker_context" && node.Content[i+1].Tag == "!!null" {
				return fmt.Errorf("worker_context must be an object")
			}
		}
	}
	var decoded plain
	if err := node.Decode(&decoded); err != nil {
		return err
	}
	*g = BundleGate(decoded)
	return nil
}

// WorkerGateDeclaration reads only the active routing owner's catalog entry.
// Callers select the route before using this; another owner's same name is irrelevant.
func (r *ComponentRouter) WorkerGateDeclaration(name string) process.GateContextDeclaration {
	if r == nil || r.manager == nil {
		return process.GateContextDeclaration{Name: name}
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := process.GateContextDeclaration{Name: name}
	mp := r.findProvider("gates")
	if mp == nil || mp.Discovered.Manifest == nil {
		return out
	}
	dp := mp.Discovered
	m := dp.Manifest
	origin := dp.Source
	if dp.Dir != "" {
		file := "plugin.yaml"
		if dp.PackageJSON != nil {
			file = "plugin.json"
		}
		origin = filepath.Join(dp.Dir, file)
	}
	out.Source = fmt.Sprintf("%s@%s (%s; source=%s) bundle.gates", m.Name, m.Version, origin, dp.Source)
	if m.Bundle != nil {
		for _, g := range m.Bundle.Gates {
			if g.Name != name {
				continue
			}
			limit, _ := g.evaluationLimit()
			out.EvaluationTimeout = limit.duration
			out.ValidateEvaluationPolicy = limit.validatePolicy
			if g.WorkerContext != nil {
				copy := *g.WorkerContext
				out.WorkerContext = &copy
			}
			break
		}
	}
	return out
}
