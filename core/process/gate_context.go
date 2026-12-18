package process

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/core/jsonstrict"
)

// WorkerContextSupport declares input compatibility, not handler availability.
// An absent declaration is unspecified for legacy providers.
type WorkerContextSupport struct {
	BindingValidation bool   `json:"binding_validation,omitempty" yaml:"binding_validation,omitempty"`
	Supported         bool   `json:"supported" yaml:"supported"`
	Reason            string `json:"reason,omitempty" yaml:"reason,omitempty"`
}

func (s WorkerContextSupport) Validate() error {
	if s.Supported && s.BindingValidation {
		return fmt.Errorf("binding_validation requires supported: false")
	}
	if !s.Supported && strings.TrimSpace(s.Reason) == "" {
		return fmt.Errorf("unsupported worker_context requires a nonblank reason")
	}
	return nil
}

func (s *WorkerContextSupport) UnmarshalJSON(raw []byte) error {
	var wire struct {
		BindingValidation bool   `json:"binding_validation"`
		Supported         *bool  `json:"supported"`
		Reason            string `json:"reason"`
	}
	if err := jsonstrict.Decode(raw, &wire); err != nil {
		return fmt.Errorf("worker_context: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}
	if wire.Supported == nil {
		return fmt.Errorf("worker_context requires boolean supported")
	}
	if reason, ok := fields["reason"]; ok && string(reason) == "null" {
		return fmt.Errorf("worker_context reason must be a string")
	}
	if string(fields["binding_validation"]) == "null" {
		return fmt.Errorf("worker_context binding_validation must be boolean")
	}
	*s = WorkerContextSupport{BindingValidation: wire.BindingValidation, Supported: *wire.Supported, Reason: wire.Reason}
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
		case "binding_validation":
			if value.Tag != "!!bool" {
				return fmt.Errorf("worker_context binding_validation must be boolean")
			}
			if err := value.Decode(&decoded.BindingValidation); err != nil {
				return err
			}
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
	EvaluationTimeout        time.Duration
	ValidateEvaluationPolicy bool
	Name                     string
	Source                   string
	WorkerContext            *WorkerContextSupport
}

// GateContextScope identifies exact binding occurrences in one execution.
// Worker=false leaves evidence-rich non-worker evaluation unrestricted.
type GateContextScope struct {
	RunDeadline           time.Time // Enclosing worker run only. Dispatch preparation has its own clock.
	LoadPolicy            bool      // Initial load, even if an artifact boundary hides later occurrences.
	Source, Start, Target string
	Bindings              []int
	Worker                bool
}

// GateContextError is an input/configuration refusal, never an unavailable judge.
type GateContextError struct {
	Index                                                   int
	Gate, From, To, Provider, Reason, Source, Start, Target string
}

func (e *GateContextError) Error() string {
	return fmt.Sprintf("worker_context_unsupported: gate %q on %q -> %q (gate_bindings[%d]) cannot evaluate worker context for dispatch %q..%q (workflow=%q provider=%q): %s; move the binding off the worker path or supply the required evidence through a non-worker caller", e.Gate, e.From, e.To, e.Index, e.Start, e.Target, e.Source, e.Provider, e.Reason)
}

// ValidateGateContext checks only supplied occurrences, using selected evaluators.
// Neither absence waivers nor runtime unavailable policy waive incompatibility.
func ValidateGateContext(def *ProcessDefinition, declarations map[string]GateContextDeclaration, scope GateContextScope) error {
	return ValidateGateBindings(def, declarations, scope, nil)
}

// BindingValidator verifies one configured occurrence with its selected owner.
type BindingValidator func(index int, binding GateBinding) error

// ValidateGateBindings checks the selected occurrences independently, in order.
func ValidateGateBindings(def *ProcessDefinition, declarations map[string]GateContextDeclaration, scope GateContextScope, validate BindingValidator) error {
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
		b := def.GateBindings[i]
		if err := ValidateGateOccurrence(i, b, declarations[b.Gate], scope, validate); err != nil {
			return err
		}
	}
	return nil
}

// ValidateGateOccurrence also supports an isolated input restored from a checkpoint.
func ValidateGateOccurrence(index int, b GateBinding, d GateContextDeclaration, s GateContextScope, validate BindingValidator) error {
	if !s.Worker {
		return nil
	}
	refuse := func(reason string) error {
		return &GateContextError{Index: index, Gate: b.Gate, From: b.From, To: b.To, Provider: d.Source, Reason: reason, Source: s.Source, Start: s.Start, Target: s.Target}
	}
	support := d.WorkerContext
	if support != nil {
		if d.Name != b.Gate {
			return fmt.Errorf("gate context declaration identity mismatch for %q", b.Gate)
		}
		if err := support.Validate(); err != nil {
			return fmt.Errorf("gate %q provider %q: %w", b.Gate, d.Source, err)
		}
	}
	if len(b.Options) > 0 {
		if support == nil || !support.BindingValidation {
			return refuse("selected evaluator does not support binding options")
		}
		if validate == nil {
			return refuse("gates.validate_binding unavailable")
		}
		b.Options = slices.Clone(b.Options)
		if err := validate(index, b); err != nil {
			return refuse(err.Error())
		}
		return nil
	}
	if support != nil && !support.Supported {
		return refuse(support.Reason)
	}
	return nil
}
