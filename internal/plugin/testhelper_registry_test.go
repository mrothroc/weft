package plugin

import (
	"context"
	"encoding/json"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	coreresult "wefthq.dev/weft/core/result"
	"wefthq.dev/weft/internal/process"
)

// stubGate is a minimal gate implementation that returns one finding with a
// configurable gate name, finding category, and severity. It implements
// EvaluateJSON so the handler path (which expects a gateDetailsEnvelope in
// Details) receives a proper response. The stub has no dependency on plugin
// implementations — tests that verify real gate behaviour live in
// plugins/weft-local/.
type stubGate struct {
	gateName string
	category string
	severity string
}

func (g *stubGate) Name() string            { return g.gateName }
func (g *stubGate) Type() coregate.GateType { return coregate.Deterministic }
func (g *stubGate) Check(_ context.Context, _ coregate.StageOutput) (coregate.GateResult, error) {
	return coregate.GateResult{
		Passed:   false,
		GateName: g.gateName,
		Violations: []coregate.Violation{
			{Type: g.category, Description: "stub finding", Severity: g.severity},
		},
	}, nil
}

// EvaluateJSON implements the jsonEvaluatableGate interface expected by
// process.EvaluateGateJSON. It returns a coreresult.Result whose Details
// field carries a gateDetailsEnvelope compatible with the handler's decoder.
func (g *stubGate) EvaluateJSON(_ context.Context, _ json.RawMessage) (*coreresult.Result, error) {
	envelope := gateDetailsEnvelope{
		Source:      g.gateName,
		Score:       50.0,
		Disposition: "NEEDS_REVISION",
		Findings: []map[string]any{
			{"category": g.category, "severity": g.severity, "message": "stub finding", "recommendation": "fix it"},
		},
		Summary: "stub gate summary",
	}
	details, _ := json.Marshal(envelope)
	return &coreresult.Result{
		Passed:   false,
		GateName: g.gateName,
		Details:  details,
	}, nil
}

// newTestSDLCRegistry builds a GateRegistry populated with stub gates whose
// names mirror the real SDLC gate set. Tests that only care about protocol
// dispatch (correct gate selected, valid JSON shape, error codes) use this
// instead of importing plugin implementations. Tests that need real gate output
// (findings content, scoring) live in plugins/weft-local/.
func newTestSDLCRegistry(t *testing.T) *process.GateRegistry {
	t.Helper()
	r := process.NewGateRegistry()

	r.RegisterGates("design", process.CommonProcess, map[string]process.GateFactory{
		"structural": func() coregate.Gate {
			return &stubGate{gateName: "StructuralGate", category: "Completeness", severity: "HIGH"}
		},
	})

	r.RegisterGates("code", process.CommonProcess, map[string]process.GateFactory{
		"static": func() coregate.Gate {
			return &stubGate{gateName: "code-static", category: "Code Quality", severity: "MEDIUM"}
		},
	})

	r.RegisterGates("plan", process.CommonProcess, map[string]process.GateFactory{
		"completeness": func() coregate.Gate {
			return &stubGate{gateName: "plan-completeness", category: "Task Definition", severity: "HIGH"}
		},
		"design-coverage": func() coregate.Gate {
			return &stubGate{gateName: "plan-design-coverage", category: "Design Coverage", severity: "MEDIUM"}
		},
	})

	return r
}
