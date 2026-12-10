package design

import (
	internaldesign "wefthq.dev/weft/plugins/weft-local/internal/gates/design"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/kbconstraint"
	gate "wefthq.dev/weft/plugins/weft-local/internal/review"
)

const DefaultThreshold = internaldesign.DefaultThreshold
const ConstraintCoverageDimension = internaldesign.ConstraintCoverageDimension

var (
	RequiredSections = internaldesign.RequiredSections
	AllSections      = internaldesign.AllSections
	DesignDimensions = internaldesign.DesignDimensions
)

type DesignInput = internaldesign.DesignInput
type StructuralGate = internaldesign.StructuralGate
type SecurityHeuristicGate = internaldesign.SecurityHeuristicGate
type DecisionSearchFunc = kbconstraint.DecisionSearchFunc
type DecisionSummary = kbconstraint.DecisionSummary
type KBConstraintGate = internaldesign.KBConstraintGate
type KnowledgeResolutionPolicy = kbconstraint.KnowledgeResolutionPolicy

func NewStructuralGate() *StructuralGate {
	return internaldesign.NewStructuralGate()
}

func NewSecurityHeuristicGate() *SecurityHeuristicGate {
	return internaldesign.NewSecurityHeuristicGate()
}

func NewKBConstraintGate(search DecisionSearchFunc) *KBConstraintGate {
	return internaldesign.NewKBConstraintGate(search)
}

// NewKBConstraintGateWithPolicy re-exports the policy-injecting constructor.
func NewKBConstraintGateWithPolicy(search DecisionSearchFunc, policy KnowledgeResolutionPolicy) *KBConstraintGate {
	return internaldesign.NewKBConstraintGateWithPolicy(search, policy)
}

// DefaultKnowledgeResolutionPolicy re-exports the canonical KB limits.
func DefaultKnowledgeResolutionPolicy() KnowledgeResolutionPolicy {
	return kbconstraint.DefaultKnowledgeResolutionPolicy()
}

// ParseSections re-exports the shared design-content parser. It accepts both
// JSON-encoded design_document payloads (e.g. agent-generated structured output) and XML-tagged
// section content (local create path) and returns the section map consumed
// by StructuralGate. See internaldesign.ParseSections for details.
func ParseSections(content string) map[string]interface{} {
	return internaldesign.ParseSections(content)
}

// IsBlockingDesignFinding re-exports the design-review blocker predicate. Pass
// it to gate.Pipeline.WithBlockingFinding so that CRITICAL findings in
// Completeness, Security/Compliance, or ESCALATE/HUMAN_DECISION action classes
// force NEEDS_REVISION even when the weighted score crosses the approval
// threshold.
func IsBlockingDesignFinding(f gate.Finding) bool {
	return internaldesign.IsBlockingDesignFinding(f)
}
