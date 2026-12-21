// Package gates implements gate families for the weft-local plugin.
package gates

import (
	"context"
	"encoding/json"
	"fmt"

	"wefthq.dev/weft/core/gate"
	designgate "wefthq.dev/weft/plugins/weft-local/internal/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
)

// minSubstantiveLength is the minimum character count for a section to be
// considered substantive by the DesignCompletenessGate.
const minSubstantiveLength = 10

// ── PlanStructureGate ───────────────────────────────────────────────────

// PlanStructureGate checks that a design document has the full canonical
// six-section contract from sharedhandlers/designs and that each section is
// non-empty, per the R3 E3 design-section adjudication (PR #616). It delegates
// section classification to the canonical design.RequiredSectionFacts core;
// violation vocabulary stays here as the wire contract.
//
// It backs the "plan_structure" gate exposed over the weft-local stdio
// protocol (see pluginserver/bridge_gates.go); its violation shape and
// severities are a cross-process contract.
//
// StageOutput.Data must be one of:
//   - map[string]interface{} — a parsed design document
//   - json.RawMessage or []byte — JSON that will be unmarshalled
//   - string — JSON that will be unmarshalled
type PlanStructureGate struct{}

func (g *PlanStructureGate) Name() string        { return "PlanStructureGate" }
func (g *PlanStructureGate) Type() gate.GateType { return gate.Deterministic }

func (g *PlanStructureGate) Check(_ context.Context, output gate.StageOutput) (gate.GateResult, error) {
	doc, err := ExtractDocument(output.Data)
	if err != nil {
		return gate.GateResult{}, fmt.Errorf("PlanStructureGate: %w", err)
	}

	var violations []gate.Violation
	for _, fact := range designgate.RequiredSectionFacts(doc) {
		if !fact.Present {
			violations = append(violations, gate.Violation{
				Type:        "completeness",
				Description: fmt.Sprintf("missing required section %q", fact.Section),
				Severity:    "critical",
				Remedy:      remedy.DefaultForGate("design_review"),
			})
			continue
		}
		if fact.Empty {
			violations = append(violations, gate.Violation{
				Type:        "completeness",
				Description: fmt.Sprintf("section %q is present but empty", fact.Section),
				Severity:    "high",
				Remedy:      remedy.DefaultForGate("design_review"),
			})
		}
	}

	return gate.GateResult{
		Passed:     len(violations) == 0,
		GateName:   g.Name(),
		Violations: violations,
	}, nil
}

var _ gate.Gate = (*PlanStructureGate)(nil)

// ── DesignCompletenessGate ──────────────────────────────────────────────

// DesignCompletenessGate checks that each required section in the full
// canonical six-section contract from sharedhandlers/designs has substantive
// content (more than minSubstantiveLength characters), per the R3 E3
// design-section adjudication (PR #616). It delegates section classification
// to the canonical design.RequiredSectionFacts core; violation vocabulary
// stays here as the wire contract.
//
// It backs the "design_completeness" gate exposed over the weft-local stdio
// protocol (see pluginserver/bridge_gates.go); its violation shape and
// severities are a cross-process contract.
type DesignCompletenessGate struct{}

func (g *DesignCompletenessGate) Name() string        { return "DesignCompletenessGate" }
func (g *DesignCompletenessGate) Type() gate.GateType { return gate.Deterministic }

func (g *DesignCompletenessGate) Check(_ context.Context, output gate.StageOutput) (gate.GateResult, error) {
	doc, err := ExtractDocument(output.Data)
	if err != nil {
		return gate.GateResult{}, fmt.Errorf("DesignCompletenessGate: %w", err)
	}

	var violations []gate.Violation
	for _, fact := range designgate.RequiredSectionFacts(doc) {
		if !fact.Present {
			violations = append(violations, gate.Violation{
				Type:        "completeness",
				Description: fmt.Sprintf("missing required section %q", fact.Section),
				Severity:    "critical",
				Remedy:      remedy.DefaultForGate("design_review"),
			})
			continue
		}
		if fact.FlatLength < minSubstantiveLength {
			violations = append(violations, gate.Violation{
				Type:        "depth",
				Description: fmt.Sprintf("section %q has insufficient content (%d chars, minimum %d)", fact.Section, fact.FlatLength, minSubstantiveLength),
				Severity:    "high",
				Remedy:      remedy.DefaultForGate("design_review"),
			})
		}
	}

	return gate.GateResult{
		Passed:     len(violations) == 0,
		GateName:   g.Name(),
		Violations: violations,
	}, nil
}

var _ gate.Gate = (*DesignCompletenessGate)(nil)

// ── helpers ─────────────────────────────────────────────────────────────

// ExtractDocument coerces StageOutput.Data into a map[string]interface{}.
// It is shared with pluginserver's stochastic evidence gate.
func ExtractDocument(data any) (map[string]interface{}, error) {
	switch v := data.(type) {
	case map[string]interface{}:
		return v, nil
	case json.RawMessage:
		var m map[string]interface{}
		if err := json.Unmarshal(v, &m); err != nil {
			return nil, fmt.Errorf("cannot unmarshal json.RawMessage: %w", err)
		}
		return m, nil
	case []byte:
		var m map[string]interface{}
		if err := json.Unmarshal(v, &m); err != nil {
			return nil, fmt.Errorf("cannot unmarshal []byte: %w", err)
		}
		return m, nil
	case string:
		var m map[string]interface{}
		if err := json.Unmarshal([]byte(v), &m); err != nil {
			return nil, fmt.Errorf("cannot unmarshal string: %w", err)
		}
		return m, nil
	default:
		return nil, fmt.Errorf("unsupported data type %T; expected map, JSON bytes, or JSON string", data)
	}
}
