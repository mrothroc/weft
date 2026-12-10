package process

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"
)

// WorkerContextSupport declares input compatibility, not handler availability.
// An absent declaration is unspecified for legacy providers.
type WorkerContextSupport struct {
	Supported bool   `json:"supported" yaml:"supported"`
	Reason    string `json:"reason,omitempty" yaml:"reason,omitempty"`
}

func (s WorkerContextSupport) Validate() error {
	if !s.Supported && strings.TrimSpace(s.Reason) == "" {
		return fmt.Errorf("unsupported worker_context requires a nonblank reason")
	}
	return nil
}

func (s *WorkerContextSupport) UnmarshalJSON(raw []byte) error {
	var wire struct {
		Supported *bool  `json:"supported"`
		Reason    string `json:"reason"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return fmt.Errorf("worker_context: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if wire.Supported == nil {
		return fmt.Errorf("worker_context requires boolean supported")
	}
	if reason, ok := fields["reason"]; ok && bytes.Equal(bytes.TrimSpace(reason), []byte("null")) {
		return fmt.Errorf("worker_context reason must be a string")
	}
	*s = WorkerContextSupport{Supported: *wire.Supported, Reason: wire.Reason}
	return s.Validate()
}

func (s *WorkerContextSupport) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("worker_context must be an object")
	}
	seen := map[string]bool{}
	var decoded WorkerContextSupport
	for i := 0; i < len(node.Content); i += 2 {
		key, value := node.Content[i].Value, node.Content[i+1]
		if seen[key] {
			return fmt.Errorf("duplicate worker_context field %q", key)
		}
		seen[key] = true
		switch key {
		case "supported":
			if value.Tag != "!!bool" {
				return fmt.Errorf("worker_context supported must be boolean")
			}
			if err := value.Decode(&decoded.Supported); err != nil {
				return err
			}
		case "reason":
			if value.Tag != "!!str" {
				return fmt.Errorf("worker_context reason must be a string")
			}
			decoded.Reason = value.Value
		default:
			return fmt.Errorf("unknown worker_context field %q", key)
		}
	}
	if !seen["supported"] {
		return fmt.Errorf("worker_context requires boolean supported")
	}
	*s = decoded
	return s.Validate()
}

// GateContextDeclaration describes the evaluator selected for one opaque name.
// It is separate from the union used for static name membership.
type GateContextDeclaration struct {
	Name          string
	Source        string
	WorkerContext *WorkerContextSupport
}

// GateContextScope identifies exact binding occurrences in one execution.
// Worker=false leaves evidence-rich non-worker evaluation unrestricted.
type GateContextScope struct {
	Source, Start, Target string
	Bindings              []int
	Worker                bool
}

// GateContextError is an input/configuration refusal, never an unavailable judge.
type GateContextError struct {
	Gate, From, To, Provider, Reason, Source, Start, Target string
}

func (e *GateContextError) Error() string {
	return fmt.Sprintf("worker_context_unsupported: gate %q on %q -> %q cannot evaluate worker context for dispatch %q..%q (workflow=%q provider=%q): %s; move the binding off the worker path or supply the required evidence through a non-worker caller", e.Gate, e.From, e.To, e.Start, e.Target, e.Source, e.Provider, e.Reason)
}

// ValidateGateContext checks only supplied occurrences, using selected evaluators.
// Neither absence waivers nor runtime unavailable policy waive incompatibility.
func ValidateGateContext(def *ProcessDefinition, declarations map[string]GateContextDeclaration, scope GateContextScope) error {
	if def == nil {
		return fmt.Errorf("process definition is required for gate context validation")
	}
	if !scope.Worker {
		return nil
	}
	for _, i := range scope.Bindings {
		if i < 0 || i >= len(def.GateBindings) {
			return fmt.Errorf("invalid gate binding occurrence %d", i)
		}
		binding := def.GateBindings[i]
		declaration, ok := declarations[binding.Gate]
		if !ok || declaration.WorkerContext == nil {
			continue
		}
		if declaration.Name != binding.Gate {
			return fmt.Errorf("gate context declaration identity mismatch for %q", binding.Gate)
		}
		if err := declaration.WorkerContext.Validate(); err != nil {
			return fmt.Errorf("gate %q provider %q: %w", binding.Gate, declaration.Source, err)
		}
		if !declaration.WorkerContext.Supported {
			return &GateContextError{Gate: binding.Gate, From: binding.From, To: binding.To, Provider: declaration.Source, Reason: declaration.WorkerContext.Reason, Source: scope.Source, Start: scope.Start, Target: scope.Target}
		}
	}
	return nil
}
