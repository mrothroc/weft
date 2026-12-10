package gateprovider

import (
	"context"
	"encoding/json"

	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	designgate "wefthq.dev/weft/plugins/weft-local/gates/design"
)

type structuralDesignGate struct{ search designgate.DecisionSearchFunc }

func (structuralDesignGate) Name() string            { return "design_review" }
func (structuralDesignGate) Type() coregate.GateType { return coregate.Deterministic }
func (g structuralDesignGate) Check(ctx context.Context, output coregate.StageOutput) (coregate.GateResult, error) {
	input, err := typedAggregateInputFromStage[designgate.DesignInput](output, nil)
	if err != nil {
		return coregate.GateResult{}, err
	}
	r, err := designgate.NewDesignReviewPipeline("local", g.search).Run(ctx, input)
	if err != nil {
		return coregate.GateResult{}, err
	}
	return coregate.GateResult{GateName: g.Name(), Passed: false, Reason: r.Summary, Violations: r.GateViolations()}, nil
}
func (g structuralDesignGate) EvaluateJSON(ctx context.Context, input json.RawMessage) (*coreresult.Result, error) {
	parsed, err := decodeJSONInput[designgate.DesignInput](input)
	if err != nil {
		return nil, err
	}
	r, err := designgate.NewDesignReviewPipeline("local", g.search).Run(ctx, parsed)
	if err != nil {
		return nil, err
	}
	return r.ToCoreResult(g.Name())
}
