package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"wefthq.dev/weft/internal/process"
)

// gateEvalRequest is the expected JSON structure for gate evaluation params.
type gateEvalRequest struct {
	GateName    string          `json:"gate_name"`
	ProcessName string          `json:"process_name"`
	Input       json.RawMessage `json:"input"`
}

// GateHandlerResult is the response format for gate evaluation results.
type GateHandlerResult struct {
	GateName    string           `json:"gate_name"`
	Findings    []map[string]any `json:"findings"`
	Score       float64          `json:"score"`
	Disposition string           `json:"disposition"`
	Summary     string           `json:"summary,omitempty"`
}

type gateDetailsEnvelope struct {
	Source        string           `json:"source"`
	Score         float64          `json:"score"`
	Disposition   string           `json:"disposition"`
	Findings      []map[string]any `json:"findings"`
	ScopedSummary string           `json:"in_scope_summary,omitempty"`
	Summary       string           `json:"summary"`
}

func (e gateDetailsEnvelope) effectiveSummary() string {
	if e.ScopedSummary != "" {
		return e.ScopedSummary
	}
	return e.Summary
}

// NewGateHandler returns a HandlerFunc that evaluates gate requests using the
// provided GateRegistry. The handler parses the gate_name from the request
// params, looks up the gate, deserializes the input into the correct type,
// runs the gate check, scores the findings, and returns a GateHandlerResult.
//
// The returned function is compatible with EmbeddedTransport.RegisterHandler:
//
//	transport.RegisterHandler("gates", "evaluate", NewGateHandler(registry))
func NewGateHandler(registry *process.GateRegistry) HandlerFunc {
	return func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var req gateEvalRequest
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, &ProtocolError{
				Code:    "INVALID_PARAMS",
				Message: fmt.Sprintf("failed to parse gate evaluation params: %v", err),
			}
		}

		// Default to common process if no process name specified.
		processName := req.ProcessName
		if processName == "" {
			processName = process.CommonProcess
		}

		lookup, err := registry.LookupGate(processName, req.GateName)
		if err == nil {
			return runGate(ctx, lookup.Family, lookup.Factory, req.Input)
		}

		return nil, &ProtocolError{
			Code:    "UNKNOWN_GATE",
			Message: fmt.Sprintf("unknown gate %q for process %q; available: %v", req.GateName, processName, registry.AvailableGatesForProcess(processName)),
		}
	}
}

func runGate(ctx context.Context, family string, factory process.GateFactory, rawInput json.RawMessage) (json.RawMessage, error) {
	registered := factory()
	evalResult, err := process.EvaluateGateJSON(ctx, registered, rawInput)
	if err != nil {
		var invalid *process.InvalidGateInputError
		if errors.As(err, &invalid) {
			return nil, &ProtocolError{
				Code:    "INVALID_INPUT",
				Message: fmt.Sprintf("failed to parse %s gate input: %v", family, invalid),
			}
		}
		return nil, &ProtocolError{
			Code:    "GATE_ERROR",
			Message: fmt.Sprintf("%s gate %q failed: %v", family, registered.Name(), err),
		}
	}

	var details gateDetailsEnvelope
	if len(evalResult.Details) == 0 {
		return nil, &ProtocolError{
			Code:    "GATE_ERROR",
			Message: fmt.Sprintf("%s gate %q produced an empty details payload", family, registered.Name()),
		}
	}
	if decodeErr := json.Unmarshal(evalResult.Details, &details); decodeErr != nil {
		return nil, &ProtocolError{
			Code:    "GATE_ERROR",
			Message: fmt.Sprintf("%s gate %q produced an undecodable result: %v", family, registered.Name(), decodeErr),
		}
	}
	result := GateHandlerResult{
		GateName:    details.Source,
		Findings:    details.Findings,
		Score:       details.Score,
		Disposition: details.Disposition,
		Summary:     details.effectiveSummary(),
	}

	data, err := json.Marshal(result)
	if err != nil {
		return nil, &ProtocolError{
			Code:    "MARSHAL_ERROR",
			Message: fmt.Sprintf("failed to marshal gate result: %v", err),
		}
	}
	return data, nil
}
