//go:build unix

package adhoctest

import (
	"context"
	"errors"

	"wefthq.dev/weft/core/gate"
)

type RefusingRangeGate struct{ Calls []string }

func (g *RefusingRangeGate) RunGates(_ context.Context, names []string, _ gate.StageOutput) (*gate.RunResult, error) {
	g.Calls = append(g.Calls, names...)
	return nil, &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("fixture evaluator unavailable")}
}
