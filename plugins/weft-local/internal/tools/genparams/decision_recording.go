package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"

	"gopkg.in/yaml.v3"
)

const (
	decisionSpecPath    = "../../../specs/resource/openapi.yaml"
	decisionOverlayPath = "decision-recording.overlay.yaml"
	decisionPolicyPath  = "../internal/paramcontract/decision_recording.json"
)

type decisionOverlay struct {
	Fields map[string]struct {
		From        string   `yaml:"from"`
		Description *string  `yaml:"description"`
		Enum        []string `yaml:"enum"`
	} `yaml:"fields"`
	Required []string `yaml:"required"`
}

type mergedDecision struct {
	properties map[string]map[string]any
	required   []string
	enums      map[string][]string
}

func mergeDecisionRecording(specBytes, overlayBytes []byte) (mergedDecision, error) {
	var spec struct {
		Components struct {
			Schemas map[string]struct {
				Properties map[string]map[string]any `yaml:"properties"`
				Required   []string                  `yaml:"required"`
			} `yaml:"schemas"`
		} `yaml:"components"`
	}
	if err := yaml.Unmarshal(specBytes, &spec); err != nil {
		return mergedDecision{}, fmt.Errorf("%s: %w", decisionSpecPath, err)
	}
	neutral := spec.Components.Schemas["CreateDecision"]
	if len(neutral.Properties) == 0 {
		return mergedDecision{}, fmt.Errorf("%s: CreateDecision has no properties", decisionSpecPath)
	}
	if len(neutral.Required) != 0 {
		return mergedDecision{}, fmt.Errorf("%s: CreateDecision required policy belongs in the overlay", decisionSpecPath)
	}

	var overlay decisionOverlay
	decoder := yaml.NewDecoder(bytes.NewReader(overlayBytes))
	decoder.KnownFields(true)
	if err := decoder.Decode(&overlay); err != nil {
		return mergedDecision{}, fmt.Errorf("%s: %w", decisionOverlayPath, err)
	}
	var extra yaml.Node
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return mergedDecision{}, fmt.Errorf("%s: expected one YAML document", decisionOverlayPath)
	}
	if len(overlay.Fields) == 0 {
		return mergedDecision{}, fmt.Errorf("%s: no fields", decisionOverlayPath)
	}
	if len(overlay.Required) == 0 {
		return mergedDecision{}, fmt.Errorf("%s: no required payload fields", decisionOverlayPath)
	}

	merged := mergedDecision{
		properties: make(map[string]map[string]any, len(overlay.Fields)),
		required:   overlay.Required,
		enums:      map[string][]string{},
	}
	for _, wire := range slices.Sorted(maps.Keys(overlay.Fields)) {
		field := overlay.Fields[wire]
		if wire == "" || wire == "action" {
			return mergedDecision{}, fmt.Errorf("%s: invalid payload property %q", decisionOverlayPath, wire)
		}
		base, exists := neutral.Properties[field.From]
		if !exists {
			return mergedDecision{}, fmt.Errorf("%s: %s maps to missing neutral property %q", decisionOverlayPath, wire, field.From)
		}
		property := maps.Clone(base)
		kind, _ := property["type"].(string)
		kinds, _ := property["type"].([]any)
		if kind == "" && len(kinds) == 0 {
			return mergedDecision{}, fmt.Errorf("%s: neutral property %q needs an inline type", decisionSpecPath, field.From)
		}
		for _, item := range kinds {
			if name, ok := item.(string); !ok || name == "" {
				return mergedDecision{}, fmt.Errorf("%s: neutral property %q needs nonempty type names", decisionSpecPath, field.From)
			}
		}
		if _, exists := property["enum"]; exists {
			return mergedDecision{}, fmt.Errorf("%s: enum for %q belongs in the overlay", decisionSpecPath, field.From)
		}
		if field.Description != nil {
			property["description"] = *field.Description
		}
		if field.Enum != nil {
			if kind != "string" || len(field.Enum) == 0 {
				return mergedDecision{}, fmt.Errorf("%s: %q needs a nonempty enum on a string property", decisionOverlayPath, wire)
			}
			property["enum"] = field.Enum
			merged.enums[wire] = field.Enum
		}
		merged.properties[wire] = property
	}
	seen := map[string]bool{}
	for _, name := range merged.required {
		if _, exists := merged.properties[name]; !exists {
			return mergedDecision{}, fmt.Errorf("%s: required field %q has no merged property", decisionOverlayPath, name)
		}
		if seen[name] {
			return mergedDecision{}, fmt.Errorf("%s: duplicate required field %q", decisionOverlayPath, name)
		}
		seen[name] = true
	}

	return merged, nil
}

func (m mergedDecision) replaceBranch(data []byte, action string) ([]byte, error) {
	var schema struct {
		OneOf []json.RawMessage `json:"oneOf"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		return nil, err
	}
	var original json.RawMessage
	var branch map[string]json.RawMessage
	matches := 0
	for _, raw := range schema.OneOf {
		var candidate struct {
			Properties struct {
				Action struct {
					Const string `json:"const"`
				} `json:"action"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(raw, &candidate); err != nil {
			return nil, err
		}
		if candidate.Properties.Action.Const == action {
			original = raw
			matches++
		}
	}
	if matches != 1 {
		return nil, fmt.Errorf("found %d branches for %s", matches, action)
	}
	if bytes.Count(data, original) != 1 {
		return nil, fmt.Errorf("cannot locate unique %s branch bytes", action)
	}
	if err := json.Unmarshal(original, &branch); err != nil {
		return nil, err
	}
	var originalProperties map[string]json.RawMessage
	if err := json.Unmarshal(branch["properties"], &originalProperties); err != nil {
		return nil, err
	}
	props := make(map[string]any, len(m.properties)+1)
	for name, def := range m.properties {
		props[name] = def
	}
	props["action"] = originalProperties["action"]
	updated := make(map[string]any, len(branch))
	for key, value := range branch {
		updated[key] = value
	}
	updated["properties"] = props
	updated["required"] = append([]string{"action"}, m.required...)
	payload, err := json.MarshalIndent(updated, "    ", "  ")
	if err != nil {
		return nil, err
	}
	return bytes.Replace(data, original, payload, 1), nil
}

func decisionOutputs() (map[string][]byte, []byte, error) {
	spec, err := os.ReadFile(decisionSpecPath)
	if err != nil {
		return nil, nil, err
	}
	overlay, err := os.ReadFile(decisionOverlayPath)
	if err != nil {
		return nil, nil, err
	}
	merged, err := mergeDecisionRecording(spec, overlay)
	if err != nil {
		return nil, nil, err
	}
	full := map[string][]byte{}
	for _, target := range []struct{ file, action string }{
		{"full/decisions.json", "create"},
		{"full/knowledge.json", "decide"},
	} {
		carrier, err := os.ReadFile(target.file)
		if err != nil {
			return nil, nil, err
		}
		full[target.file], err = merged.replaceBranch(carrier, target.action)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", target.file, err)
		}
	}
	policy, err := json.MarshalIndent(struct {
		Required []string            `json:"required"`
		Enums    map[string][]string `json:"enums"`
	}{merged.required, merged.enums}, "", "  ")
	return full, append(policy, '\n'), err
}
