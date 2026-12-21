// Package gateprovider exposes the SDLC plugin's deterministic gate
// factories to the process gate registry. The JSONGateFactory adapter
// in this file wraps a typed review.Gate[T] as a core gate with JSON
// boundary decoding and a review.Pipeline[T] runner.
//
// JSONGateFactory previously lived at internal/process.JSONGateFactory
// (alongside its CoreJSONGateFactory cousin). It was moved here
// because:
//   - It depends on review.Pipeline[T] / review.Dimension, which were
//     moved out of internal/gate into the SDLC plugin's review package
//     in an earlier refactor.
//   - internal/process must not import the plugin (boundary enforced
//     by test/integration/import_graph_test.go), so the typed-Gate
//     adapter must live on the plugin side.
//   - CoreJSONGateFactory stays in internal/process because it adapts
//     plain coregate.Gate (no typed Gate dependency) and is therefore
//     plugin-agnostic.
//
// The Spec accepts review.Gate[T] directly — the plugin gate
// implementations now produce []review.Finding natively, so the
// legacy internalgate adapter is gone.
package gateprovider

import (
	"context"
	"encoding/json"
	"fmt"

	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/gates/remedy"
	"wefthq.dev/weft/plugins/weft-local/review"
)

// JSONGateSpec adapts a review.Gate[T] implementation into the canonical
// core gate contract. JSON decoding stays at the process/plugin
// boundary; after decoding, gates run inside a review.Pipeline[T].
type JSONGateSpec[T any] struct {
	New        func() review.Gate[T]
	Dimensions []review.Dimension
	Threshold  float64
}

// JSONGateFactory wraps a typed gate factory as a process.GateFactory.
// The returned factory produces a coregate.Gate that the process
// registry stores; at evaluation time the gate decodes raw JSON into
// T, runs through a fresh review.Pipeline[T], and emits a
// coreresult.Result whose Details payload carries the rich
// review.ReviewResult so downstream consumers can decode it via
// review.FromCoreResult.
func JSONGateFactory[T any](spec JSONGateSpec[T]) process.GateFactory {
	gateName := spec.New().Name()
	return func() coregate.Gate {
		return &jsonTypedGate[T]{
			name:       gateName,
			newGate:    spec.New,
			dimensions: spec.Dimensions,
			threshold:  spec.Threshold,
		}
	}
}

// jsonTypedGate satisfies coregate.Gate and additionally exposes
// EvaluateJSON (matching the optional jsonEvaluatableGate interface
// detected by process.EvaluateGateJSON) so the JSON-input MCP path
// gets the rich review.ReviewResult-bearing coreresult.Result without
// an extra round of coregate.Violation flattening.
type jsonTypedGate[T any] struct {
	name       string
	newGate    func() review.Gate[T]
	dimensions []review.Dimension
	threshold  float64
}

func (g *jsonTypedGate[T]) Name() string { return g.name }

func (g *jsonTypedGate[T]) Type() coregate.GateType { return coregate.Deterministic }

// Check satisfies coregate.Gate. It accepts a StageOutput whose Data
// is either the typed T directly, raw JSON bytes, or a marshalable
// value; in every case the typed value drives Pipeline.Run, and the
// returned coregate.GateResult is derived from the ReviewResult.
func (g *jsonTypedGate[T]) Check(ctx context.Context, output coregate.StageOutput) (coregate.GateResult, error) {
	input, err := typedInputFromStage[T](output)
	if err != nil {
		return coregate.GateResult{}, err
	}
	rr, err := g.run(ctx, input)
	if rr == nil {
		return coregate.GateResult{}, err
	}
	return coreGateResultFromReview(g.name, rr), err
}

// EvaluateJSON is the rich-result entry point detected by
// process.EvaluateGateJSON. It returns the full ReviewResult-bearing
// coreresult.Result so callers can decode review.FromCoreResult and
// recover Score / Disposition / Findings / Summary intact.
func (g *jsonTypedGate[T]) EvaluateJSON(ctx context.Context, rawInput json.RawMessage) (*coreresult.Result, error) {
	input, err := decodeJSONInput[T](rawInput)
	if err != nil {
		return nil, err
	}
	rr, runErr := g.run(ctx, input)
	if rr == nil {
		return nil, runErr
	}
	cr, convErr := review.ToCoreResult(*rr, g.name)
	if convErr != nil {
		return nil, convErr
	}
	return &cr, runErr
}

// run drives the typed gate through a review.Pipeline.
func (g *jsonTypedGate[T]) run(ctx context.Context, input T) (*review.ReviewResult, error) {
	typedGate := g.newGate()
	pipeline := review.NewPipeline(typedGate.Name(), g.dimensions, g.threshold, typedGate)
	return pipeline.Run(ctx, input)
}

// coreGateResultFromReview lifts a review.ReviewResult into the
// neutral coregate.GateResult shape used by the plain coregate.Check
// path. Findings flatten into Violations one-for-one; ActionClass is
// carried via the per-violation Annotations slice (matching the
// contract in internal/process/gate_contracts.go for the
// CoreJSONGate equivalent).
func coreGateResultFromReview(gateName string, rr *review.ReviewResult) coregate.GateResult {
	violations := make([]coregate.Violation, 0, len(rr.Findings))
	annotations := make([]any, 0, len(rr.Findings))
	for _, f := range rr.Findings {
		rem := f.Remedy
		if rem == nil || !rem.Valid() {
			rem = remedy.DefaultForGate(gateName)
		}
		violations = append(violations, coregate.Violation{
			Type:        f.RecommendationText(),
			Description: f.Message,
			Severity:    f.Severity,
			Remedy:      rem,
		})
		if ac := f.ActionClass; ac != "" {
			annotations = append(annotations, map[string]any{"action_class": ac})
		} else {
			annotations = append(annotations, nil)
		}
	}
	return coregate.GateResult{
		Passed:      rr.Disposition == review.DispositionApproved,
		GateName:    gateName,
		Reason:      rr.EffectiveSummary(),
		Violations:  violations,
		Annotations: annotations,
	}
}

// typedInputFromStage extracts a typed T from a StageOutput. Mirrors
// the behavior previously in internal/process.gate_contracts.go.
func typedInputFromStage[T any](output coregate.StageOutput) (T, error) {
	if input, ok := output.Data.(T); ok {
		return input, nil
	}
	switch data := output.Data.(type) {
	case json.RawMessage:
		return decodeJSONInput[T](data)
	case []byte:
		return decodeJSONInput[T](json.RawMessage(data))
	case string:
		return decodeJSONInput[T](json.RawMessage(data))
	default:
		raw, err := json.Marshal(data)
		if err != nil {
			var zero T
			return zero, &process.InvalidGateInputError{Err: fmt.Errorf("marshal stage data: %w", err)}
		}
		return decodeJSONInput[T](raw)
	}
}

// decodeJSONInput unmarshals raw JSON into a typed T, wrapping decode
// errors in process.InvalidGateInputError so callers can distinguish
// boundary-decode failures from real gate evaluation errors.
func decodeJSONInput[T any](rawInput json.RawMessage) (T, error) {
	var input T
	if err := json.Unmarshal(rawInput, &input); err != nil {
		return input, &process.InvalidGateInputError{Err: err}
	}
	return input, nil
}
