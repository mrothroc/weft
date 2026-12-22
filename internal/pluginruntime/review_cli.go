package pluginruntime

import (
	"fmt"
	"sync"

	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
)

// GateResultDecoder maps a neutral result envelope to the worker gate result
// shape. Plugins may register a richer decoder, but host callers can fall
// back to GateResultFromNeutralResult.
type GateResultDecoder interface {
	GateResultFromCoreResult(string, *coreresult.Result) (coregate.GateResult, string, error)
}

var gateResultDecoders = struct {
	sync.RWMutex
	byPlugin map[string]GateResultDecoder
}{
	byPlugin: map[string]GateResultDecoder{},
}

// RegisterGateResultDecoder registers a plugin-owned decoder for rich review
// results returned through neutral core/result envelopes.
func RegisterGateResultDecoder(pluginName string, decoder GateResultDecoder) {
	if pluginName == "" || decoder == nil {
		return
	}
	gateResultDecoders.Lock()
	defer gateResultDecoders.Unlock()
	gateResultDecoders.byPlugin[pluginName] = decoder
}

// GateResultDecoderFor returns the optional gate-result decoder registered for
// a plugin.
func GateResultDecoderFor(pluginName string) GateResultDecoder {
	gateResultDecoders.RLock()
	defer gateResultDecoders.RUnlock()
	return gateResultDecoders.byPlugin[pluginName]
}

// GateResultFromNeutralResult is the host fallback decoder for plugins that
// return a fully-populated neutral result envelope.
func GateResultFromNeutralResult(name string, cr *coreresult.Result) (coregate.GateResult, string, error) {
	if cr == nil {
		return coregate.GateResult{}, "", fmt.Errorf("nil review result")
	}
	if err := coreresult.ValidateDisputeAcknowledgements(cr.DisputeAcknowledgements); err != nil {
		return coregate.GateResult{}, "", err
	}
	gateName := name
	if gateName == "" {
		gateName = cr.GateName
	}
	gr := coregate.GateResult{
		GateName:                gateName,
		Passed:                  cr.Passed,
		NotApplicable:           cr.NotApplicable,
		EvaluationSkipped:       cr.EvaluationSkipped,
		NoChangeValidated:       cr.NoChangeValidated,
		Evidence:                cr.Evidence,
		Reason:                  cr.Reason,
		Diagnostic:              cr.Diagnostic,
		DisputeAcknowledgements: append([]coreresult.DisputeAcknowledgement(nil), cr.DisputeAcknowledgements...),
	}
	// coregate.Violation is an alias for coreresult.Violation, so the neutral
	// result's violations are used directly — no per-field conversion.
	gr.Violations = append(gr.Violations, cr.Violations...)
	for _, annotation := range cr.ViolationAnnotations {
		if annotation == nil {
			gr.Annotations = append(gr.Annotations, nil)
		} else {
			gr.Annotations = append(gr.Annotations, annotation)
		}
	}
	disposition := "needs_revision"
	if cr.NotApplicable {
		disposition = "not_applicable"
	} else if cr.Passed {
		disposition = "approved"
	}
	return gr, disposition, nil
}
