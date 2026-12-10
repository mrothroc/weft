package gateprovider

import (
	"fmt"

	coregate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/process"
	codegate "wefthq.dev/weft/plugins/weft-local/gates/code"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
	plangate "wefthq.dev/weft/plugins/weft-local/gates/plan"
	"wefthq.dev/weft/plugins/weft-local/review"
)

// SDLCGateProvider provides weft-local's deterministic SDLC gates.
type SDLCGateProvider struct {
	// DecisionSearch is bound by an embedder that has the scoped knowledge
	// service. The store-free host initializer leaves the aggregate unavailable.
	DecisionSearch designgate.DecisionSearchFunc
}

// RegisterProcessGates installs the single canonical SDLC process gate catalog:
// design_review, code_review, and plan_review aggregates plus their component
// gates and build-test.
func (p SDLCGateProvider) RegisterProcessGates(registry *process.GateRegistry, processName string) error {
	if registry == nil {
		return fmt.Errorf("gate registry is required")
	}
	if processName == "" {
		return fmt.Errorf("process name is required")
	}

	registry.RegisterGates("design", processName, p.DesignGates())
	registry.RegisterGates("code", processName, p.CodeGates())
	registry.RegisterGates("plan", processName, p.PlanGates())
	registry.RegisterGates("design", processName, p.DesignAggregateGates())
	registry.RegisterGates("code", processName, p.CodeAggregateGates())
	registry.RegisterGates("plan", processName, p.PlanAggregateGates())
	registry.RegisterGates("verification", processName, p.VerificationGates())

	return nil
}

func (p SDLCGateProvider) DesignGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"structural": JSONGateFactory(JSONGateSpec[designgate.DesignInput]{
			New:        func() review.Gate[designgate.DesignInput] { return designgate.NewStructuralGate() },
			Dimensions: designgate.DesignDimensions,
			Threshold:  designgate.DefaultThreshold,
		}),
	}
}

func (p SDLCGateProvider) DesignAggregateGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{"design_review": func() coregate.Gate {
		return structuralDesignGate{search: p.DecisionSearch}
	}}
}

func (p SDLCGateProvider) CodeGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"static": JSONGateFactory(JSONGateSpec[codegate.CodeInput]{
			New:        func() review.Gate[codegate.CodeInput] { return codegate.NewStaticGate() },
			Dimensions: codegate.CodeDimensions,
			Threshold:  codegate.DefaultThreshold,
		}),
		"generated-client": JSONGateFactory(JSONGateSpec[codegate.CodeInput]{
			New:        func() review.Gate[codegate.CodeInput] { return codegate.NewGeneratedClientGate() },
			Dimensions: codegate.CodeDimensions,
			Threshold:  codegate.DefaultThreshold,
		}),
	}
}

func (p SDLCGateProvider) CodeAggregateGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"code_review": AggregateJSONGateFactory(AggregateJSONGateSpec[codegate.CodeInput]{
			Name:   "code_review",
			Source: "local",
			New: []ReviewGateFactory[codegate.CodeInput]{
				func() review.Gate[codegate.CodeInput] { return codegate.NewStaticGate() },
				func() review.Gate[codegate.CodeInput] { return codegate.NewGeneratedClientGate() },
			},
			Dimensions: codegate.CodeDimensions,
			Threshold:  codegate.DefaultThreshold,
		}),
	}
}

func (p SDLCGateProvider) VerificationGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"build-test": verificationGateFactory(),
	}
}

func (p SDLCGateProvider) PlanAggregateGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"plan_review": AggregateJSONGateFactory(AggregateJSONGateSpec[plangate.PlanInput]{
			Name:   "plan_review",
			Source: "local",
			New: []ReviewGateFactory[plangate.PlanInput]{
				func() review.Gate[plangate.PlanInput] { return plangate.NewCompletenessGate() },
				func() review.Gate[plangate.PlanInput] { return plangate.NewDesignCoverageGate() },
				func() review.Gate[plangate.PlanInput] { return plangate.NewAdvisoriesGate() },
			},
			Dimensions:        plangate.PlanDimensions,
			Threshold:         plangate.DefaultThreshold,
			ThresholdForInput: plangate.AdvisoryBudgetForInput,
			Decode:            decodePlanReviewInput,
		}),
	}
}

func (p SDLCGateProvider) PlanGates() map[string]process.GateFactory {
	return map[string]process.GateFactory{
		"completeness": JSONGateFactory(JSONGateSpec[plangate.PlanInput]{
			New:        func() review.Gate[plangate.PlanInput] { return plangate.NewCompletenessGate() },
			Dimensions: plangate.PlanDimensions,
			Threshold:  plangate.DefaultThreshold,
		}),
		"design-coverage": JSONGateFactory(JSONGateSpec[plangate.PlanInput]{
			New:        func() review.Gate[plangate.PlanInput] { return plangate.NewDesignCoverageGate() },
			Dimensions: plangate.PlanDimensions,
			Threshold:  plangate.DefaultThreshold,
		}),
	}
}
