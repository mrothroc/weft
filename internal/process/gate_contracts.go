package process

import (
	"context"
	"encoding/json"
	"strings"

	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
)

// GateFactory creates a new canonical core gate instance for one
// evaluation.
type GateFactory func() coregate.Gate

// InvalidGateInputError reports that raw JSON could not be decoded
// into the gate's expected input shape.
type InvalidGateInputError struct {
	Err error
}

func (e *InvalidGateInputError) Error() string {
	return e.Err.Error()
}

func (e *InvalidGateInputError) Unwrap() error {
	return e.Err
}

// CoreJSONGateSpec adapts a core gate whose input can be decoded from
// JSON. Dimensions/Threshold/Category fields previously rode here so
// the adapter could synthesize a scored *internal/gate.Result. In a
// later refactor the adapter was changed to emit a neutral
// *core/result.Result and the downstream consumer (plugin-side
// review DTO) owns scoring; those fields are no longer needed.
type CoreJSONGateSpec[T any] struct {
	// Name is the external process-gate name. If empty, New().Name() is used.
	Name string
	New  func() coregate.Gate
	// Decode can customize boundary decoding. If nil, json.Unmarshal into T is
	// used. Custom decoders are useful when JSON null maps to a typed sentinel.
	Decode func(json.RawMessage) (T, error)
}

// CoreJSONGateFactory wraps a core gate with JSON boundary decoding.
func CoreJSONGateFactory[T any](spec CoreJSONGateSpec[T]) GateFactory {
	gateName := spec.Name
	if gateName == "" {
		gateName = spec.New().Name()
	}
	return func() coregate.Gate {
		return &coreJSONGate[T]{
			name:    gateName,
			newGate: spec.New,
			decode:  spec.Decode,
		}
	}
}

type coreJSONGate[T any] struct {
	name    string
	newGate func() coregate.Gate
	decode  func(json.RawMessage) (T, error)
}

func (g *coreJSONGate[T]) Name() string {
	return g.name
}

func (g *coreJSONGate[T]) Type() coregate.GateType {
	return g.newGate().Type()
}

func (g *coreJSONGate[T]) Check(ctx context.Context, output coregate.StageOutput) (coregate.GateResult, error) {
	input, err := typedInputFromStageWithDecoder(output, g.decode)
	if err != nil {
		return coregate.GateResult{}, err
	}
	return g.newGate().Check(ctx, coregate.StageOutput{
		Stage:     output.Stage,
		Data:      input,
		Artifacts: output.Artifacts,
	})
}

// EvaluateJSON satisfies the optional jsonEvaluatableGate interface
// detected by EvaluateGateJSON. It decodes raw JSON into the typed
// input, runs the wrapped core gate, and wraps the resulting
// coregate.GateResult into a neutral coreresult.Result.
func (g *coreJSONGate[T]) EvaluateJSON(ctx context.Context, rawInput json.RawMessage) (*coreresult.Result, error) {
	input, err := decodeJSONInputWithDecoder(rawInput, g.decode)
	if err != nil {
		return nil, err
	}
	result, err := g.newGate().Check(ctx, coregate.StageOutput{Data: input})
	if err != nil {
		return nil, err
	}
	cr := coreResultFromCoreGate(g.name, result)
	return &cr, nil
}

// EvaluateGateJSON evaluates a registered core gate against a raw JSON
// artifact. Gates that adapt JSON input themselves (the plugin-side
// JSONGateFactory adapter and CoreJSONGateFactory) implement
// EvaluateJSON to short-circuit the generic Check path and return a
// rich coreresult.Result whose Details payload carries the producer's
// own DTO.
//
// Plain core gates fall through to the generic Check path; the
// resulting coregate.GateResult is wrapped into a neutral
// coreresult.Result without a Details payload.
//
// Returns *coreresult.Result so the consumer can either read the
// neutral fields directly or call its own typed
// FromCoreResult-equivalent to recover the rich envelope.
func EvaluateGateJSON(ctx context.Context, g coregate.Gate, rawInput json.RawMessage) (*coreresult.Result, error) {
	if jsonGate, ok := g.(jsonEvaluatableGate); ok {
		return jsonGate.EvaluateJSON(ctx, rawInput)
	}
	result, err := g.Check(ctx, coregate.StageOutput{Data: rawInput})
	if err != nil {
		return nil, err
	}
	cr := coreResultFromCoreGate(g.Name(), result)
	return &cr, nil
}

// jsonEvaluatableGate is implemented by gates whose factories know how
// to decode a raw JSON artifact directly into their typed input. Both
// the in-process CoreJSONGateFactory and the plugin-side gateprovider
// JSONGateFactory implement it.
type jsonEvaluatableGate interface {
	EvaluateJSON(ctx context.Context, raw json.RawMessage) (*coreresult.Result, error)
}

// coreResultFromCoreGate wraps a coregate.GateResult into a neutral
// coreresult.Result. Each coregate.Violation flattens to a
// coreresult.Violation field-for-field; severity is normalized to
// upper-case. ActionClass annotations (an opaque per-violation map
// added in an earlier change) are dropped on this neutral path because the
// result has no Details DTO to carry them.
//
// Used by the fallback in EvaluateGateJSON for gates that do not
// implement jsonEvaluatableGate. Adapters that own a richer DTO
// (CoreJSONGate.EvaluateJSON, plugin JSONGate.EvaluateJSON) build
// their own coreresult.Result with a Details payload instead.
func coreResultFromCoreGate(gateName string, result coregate.GateResult) coreresult.Result {
	violations := make([]coreresult.Violation, 0, len(result.Violations))
	for _, v := range result.Violations {
		violations = append(violations, coreresult.Violation{
			Type:        strings.TrimSpace(v.Type),
			Description: v.Description,
			Severity:    normalizeSeverity(v.Severity),
		})
	}
	return coreresult.Result{
		Passed:            result.Passed,
		NotApplicable:     result.NotApplicable,
		EvaluationSkipped: result.EvaluationSkipped,
		GateName:          gateName,
		Reason:            result.Reason,
		Violations:        violations,
	}
}

func typedInputFromStageWithDecoder[T any](output coregate.StageOutput, decode func(json.RawMessage) (T, error)) (T, error) {
	if input, ok := output.Data.(T); ok {
		return input, nil
	}
	switch data := output.Data.(type) {
	case json.RawMessage:
		return decodeJSONInputWithDecoder(data, decode)
	case []byte:
		return decodeJSONInputWithDecoder(json.RawMessage(data), decode)
	case string:
		return decodeJSONInputWithDecoder(json.RawMessage(data), decode)
	default:
		raw, err := json.Marshal(data)
		if err != nil {
			var zero T
			return zero, &InvalidGateInputError{Err: err}
		}
		return decodeJSONInputWithDecoder(raw, decode)
	}
}

func decodeJSONInputWithDecoder[T any](rawInput json.RawMessage, decode func(json.RawMessage) (T, error)) (T, error) {
	if decode != nil {
		input, err := decode(rawInput)
		if err != nil {
			return input, &InvalidGateInputError{Err: err}
		}
		return input, nil
	}
	var input T
	if err := json.Unmarshal(rawInput, &input); err != nil {
		return input, &InvalidGateInputError{Err: err}
	}
	return input, nil
}

func normalizeSeverity(severity string) string {
	switch strings.ToLower(strings.TrimSpace(severity)) {
	case "critical":
		return "CRITICAL"
	case "high":
		return "HIGH"
	case "medium":
		return "MEDIUM"
	case "low":
		return "LOW"
	case "info":
		return "INFO"
	default:
		return "INFO"
	}
}
