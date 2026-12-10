package gateprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/review"
)

// ReviewGateFactory creates one typed review gate for each aggregate run.
type ReviewGateFactory[T any] func() review.Gate[T]

// AggregateJSONGateSpec adapts an ordered group of typed review gates into one
// externally named process gate.
type AggregateJSONGateSpec[T any] struct {
	Name              string
	Source            string
	New               []ReviewGateFactory[T]
	Dimensions        []review.Dimension
	Threshold         float64
	ThresholdForInput func(T) float64
	BlockFinding      func(review.Finding) bool
	Decode            func(json.RawMessage) (T, error)
}

// AggregateJSONGateFactory wraps multiple typed gates as one process gate while
// preserving the rich review.ReviewResult payload in core result details.
func AggregateJSONGateFactory[T any](spec AggregateJSONGateSpec[T]) process.GateFactory {
	gateName := strings.TrimSpace(spec.Name)
	if gateName == "" {
		for _, newGate := range spec.New {
			if newGate != nil {
				gateName = newGate().Name()
				break
			}
		}
	}
	source := strings.TrimSpace(spec.Source)
	if source == "" {
		source = gateName
	}
	newGates := append([]ReviewGateFactory[T](nil), spec.New...)

	return func() coregate.Gate {
		return &aggregateJSONGate[T]{
			name:              gateName,
			source:            source,
			newGates:          newGates,
			dimensions:        spec.Dimensions,
			threshold:         spec.Threshold,
			thresholdForInput: spec.ThresholdForInput,
			blockFinding:      spec.BlockFinding,
			decode:            spec.Decode,
		}
	}
}

type aggregateJSONGate[T any] struct {
	name              string
	source            string
	newGates          []ReviewGateFactory[T]
	dimensions        []review.Dimension
	threshold         float64
	thresholdForInput func(T) float64
	blockFinding      func(review.Finding) bool
	decode            func(json.RawMessage) (T, error)
}

func (g *aggregateJSONGate[T]) Name() string { return g.name }

func (g *aggregateJSONGate[T]) Type() coregate.GateType { return coregate.Deterministic }

func (g *aggregateJSONGate[T]) Check(ctx context.Context, output coregate.StageOutput) (coregate.GateResult, error) {
	input, err := typedAggregateInputFromStage[T](output, g.decode)
	if err != nil {
		return coregate.GateResult{}, err
	}
	rr, err := g.run(ctx, input)
	if rr == nil {
		return coregate.GateResult{}, err
	}
	return coreGateResultFromReview(g.name, rr), err
}

func (g *aggregateJSONGate[T]) EvaluateJSON(ctx context.Context, rawInput json.RawMessage) (*coreresult.Result, error) {
	input, err := decodeAggregateJSONInput[T](rawInput, g.decode)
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

func (g *aggregateJSONGate[T]) run(ctx context.Context, input T) (*review.ReviewResult, error) {
	gates := make([]review.Gate[T], 0, len(g.newGates))
	for _, newGate := range g.newGates {
		if newGate != nil {
			gates = append(gates, newGate())
		}
	}
	if len(gates) == 0 {
		return nil, fmt.Errorf("aggregate gate %q has no component gates", g.name)
	}

	threshold := g.threshold
	if g.thresholdForInput != nil {
		threshold = g.thresholdForInput(input)
	}
	pipeline := review.NewPipeline(g.source, g.dimensions, threshold, gates...)
	if g.blockFinding != nil {
		pipeline.WithBlockingFinding(g.blockFinding)
	}
	return pipeline.Run(ctx, input)
}

func typedAggregateInputFromStage[T any](output coregate.StageOutput, decode func(json.RawMessage) (T, error)) (T, error) {
	if input, ok := output.Data.(T); ok {
		return input, nil
	}
	switch data := output.Data.(type) {
	case json.RawMessage:
		return decodeAggregateJSONInput(data, decode)
	case []byte:
		return decodeAggregateJSONInput(json.RawMessage(data), decode)
	case string:
		return decodeAggregateJSONInput(json.RawMessage(data), decode)
	default:
		raw, err := json.Marshal(data)
		if err != nil {
			var zero T
			return zero, &process.InvalidGateInputError{Err: fmt.Errorf("marshal stage data: %w", err)}
		}
		return decodeAggregateJSONInput(raw, decode)
	}
}

func decodeAggregateJSONInput[T any](rawInput json.RawMessage, decode func(json.RawMessage) (T, error)) (T, error) {
	if decode == nil {
		return decodeJSONInput[T](rawInput)
	}
	input, err := decode(rawInput)
	if err != nil {
		return input, &process.InvalidGateInputError{Err: err}
	}
	return input, nil
}
