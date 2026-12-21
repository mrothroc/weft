package gateprovider

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
	verifygate "wefthq.dev/weft/plugins/weft-local/gates/verification"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/review"
)

type verificationJSONGate struct {
	evaluator  verifygate.BuildTestGate
	dimensions []review.Dimension
	threshold  float64
}

func verificationGateFactory() process.GateFactory {
	return func() gate.Gate {
		return &verificationJSONGate{
			dimensions: []review.Dimension{{Name: "Verification", Weight: 1}},
			threshold:  70,
		}
	}
}

func (g *verificationJSONGate) Name() string { return g.evaluator.Name() }

func (g *verificationJSONGate) Type() gate.GateType { return gate.Deterministic }

func (g *verificationJSONGate) Check(ctx context.Context, output gate.StageOutput) (gate.GateResult, error) {
	input, err := typedInputFromStage[verifygate.VerificationInput](output)
	if err != nil {
		return gate.GateResult{}, err
	}
	rr, degraded, err := g.evaluate(ctx, input)
	if err != nil {
		return gate.GateResult{}, err
	}
	if rr == nil {
		return gate.GateResult{GateName: g.Name(), NotApplicable: true, Reason: verifygate.ErrNotApplicable.Error()}, nil
	}
	gr := coreGateResultFromReview(g.Name(), rr)
	gr.EvaluationSkipped = degraded && gr.Passed
	for i, finding := range rr.Findings {
		gr.Violations[i].Type = finding.Category
	}
	return gr, nil
}

func (g *verificationJSONGate) EvaluateJSON(ctx context.Context, raw json.RawMessage) (*result.Result, error) {
	input, err := decodeJSONInput[verifygate.VerificationInput](raw)
	if err != nil {
		return nil, err
	}
	rr, degraded, err := g.evaluate(ctx, input)
	if err != nil {
		return nil, err
	}
	if rr == nil {
		return &result.Result{GateName: g.Name(), NotApplicable: true, Reason: verifygate.ErrNotApplicable.Error()}, nil
	}
	cr, err := review.ToCoreResult(*rr, g.Name())
	cr.EvaluationSkipped = degraded && cr.Passed
	return &cr, err
}

func (g *verificationJSONGate) evaluate(ctx context.Context, input verifygate.VerificationInput) (*review.ReviewResult, bool, error) {
	evaluation, err := g.evaluator.Evaluate(ctx, input)
	if err != nil || evaluation.NotApplicable {
		return nil, false, err
	}
	pipeline := review.NewPipeline(g.Name(), g.dimensions, g.threshold, verificationFindings(evaluation.Findings))
	rr, err := pipeline.Run(ctx, input)
	if evaluation.Blocked {
		rr.Disposition = review.DispositionNeedsRevision
		rr.Summary = evaluation.BlockReason()
	} else if evaluation.DegradedSummary != "" {
		rr.Summary = evaluation.DegradedSummary
	} else if evaluation.Declared {
		rr.Summary = "Declared verification commands passed"
	}
	for i := range rr.Findings {
		if rr.Findings[i].Remedy == nil || !rr.Findings[i].Remedy.Valid() {
			rr.Findings[i].Remedy = remedy.DefaultForGate("verification")
		}
	}
	return rr, evaluation.DegradedSummary != "", err
}

// verificationFindings lets the existing scoring pipeline consume already evaluated findings.
type verificationFindings []review.Finding

func (verificationFindings) Name() string { return (&verifygate.BuildTestGate{}).Name() }

func (findings verificationFindings) Check(context.Context, verifygate.VerificationInput) ([]review.Finding, error) {
	return findings, nil
}
