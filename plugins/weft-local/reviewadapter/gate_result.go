package reviewadapter

import (
	"fmt"
	"reflect"
	"wefthq.dev/weft/core/jsonstrict"

	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	pluginreview "wefthq.dev/weft/plugins/weft-local/internal/review"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// designReviewGateName is the gate name weft-local's structural design gate registers under.
const designReviewGateName = "design_review"

// GateResultFromCoreResult maps a neutral result to worker gate output.
func (CommandRuntime) GateResultFromCoreResult(name string, cr *coreresult.Result) (coregate.GateResult, string, error) {
	return GateResultFromCoreResult(name, cr)
}

// GateResultFromCoreResult maps a neutral gate envelope to the executor gate
// result shape used by worker mode.
func GateResultFromCoreResult(name string, cr *coreresult.Result) (coregate.GateResult, string, error) {
	if cr != nil {
		if err := coreresult.ValidateDisputeAcknowledgements(cr.DisputeAcknowledgements); err != nil {
			return coregate.GateResult{}, "", err
		}
	}
	acks := func() []coreresult.DisputeAcknowledgement {
		if cr == nil {
			return nil
		}
		return append([]coreresult.DisputeAcknowledgement(nil), cr.DisputeAcknowledgements...)
	}()
	if cr != nil && cr.NotApplicable && name != designReviewGateName {
		return coregate.GateResult{GateName: name, Reason: cr.Reason, NotApplicable: true, DisputeAcknowledgements: acks}, "not_applicable", nil
	}
	var scope string
	if cr != nil && len(cr.Details) > 0 {
		fields, err := jsonstrict.Object(cr.Details, reviewScopeKeys, jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes))
		if err != nil {
			return coregate.GateResult{}, "", err
		}
		if value, ok := fields["review_scope"]; ok {
			if string(value) == "null" {
				return coregate.GateResult{}, "", fmt.Errorf("review_scope must be a string")
			}
			if err := jsonstrict.Decode(value, &scope); err != nil {
				return coregate.GateResult{}, "", err
			}
		}
	}
	if scope == "structural" {
		structural, err := pluginreview.StructuralDesignReviewFromCore(cr)
		if err != nil {
			return coregate.GateResult{}, "", err
		}
		return coregate.GateResult{GateName: name, Passed: false, Reason: cr.Reason, Violations: structural.GateViolations(), DisputeAcknowledgements: acks}, structural.Disposition, nil
	}
	if name == designReviewGateName {
		// weft-local's design review is structural and never approves; approval
		// comes only from an independent attestation. A design_review result
		// without the structural scope (a skewed or legacy producer) must not
		// reach the generic mapping, where an APPROVED disposition would pass.
		return coregate.GateResult{GateName: name, Passed: false}, "", fmt.Errorf("design_review result without structural review scope refused: design approval requires an independent attestation")
	}

	rr, err := reviewResultFromCore(cr)
	if err != nil {
		return coregate.GateResult{}, "", err
	}
	if rr == nil {
		return coregate.GateResult{}, "", fmt.Errorf("nil review result")
	}
	gr := coregate.GateResult{
		GateName:                name,
		Reason:                  cr.Reason,
		Passed:                  rr.Disposition == pluginreview.DispositionApproved,
		EvaluationSkipped:       cr.EvaluationSkipped && rr.Disposition == pluginreview.DispositionApproved,
		DisputeAcknowledgements: acks,
	}
	for _, f := range rr.Findings {
		rem := f.Remedy
		if rem == nil || !rem.Valid() {
			rem = remedy.DefaultForGate(name)
		}
		gr.Violations = append(gr.Violations, coregate.Violation{
			Type:        f.Category,
			Description: f.Message,
			Severity:    f.Severity,
			Remedy:      rem,
		})
		gr.Annotations = append(gr.Annotations, workflow.ViolationPolicy{ActionClass: f.ActionClass})
	}
	return gr, rr.Disposition, nil
}

// Details can contain different result shapes; only the structural discriminator
// is consumed before choosing a complete decoder. Reuse its DTO field metadata.
var reviewScopeKeys = func() []string {
	field, ok := reflect.TypeFor[pluginreview.StructuralDesignReviewResult]().FieldByName("ReviewScope")
	if !ok {
		panic("structural review result has no ReviewScope field")
	}
	return jsonstrict.KeysOf(reflect.StructOf([]reflect.StructField{field}))
}()
