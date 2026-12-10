package transition

import (
	"context"
	"errors"
	"testing"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
)

func TestRunUnavailableTypedRefusal(t *testing.T) {
	cause := &gate.EvaluationError{Reason: "transport_failure", Err: errors.New("connection refused")}
	got, err := Run(context.Background(), def(process.GateBinding{From: "working", To: "done", Gate: "check"}), "working", "done", gate.StageOutput{}, map[string]GateFunc{
		"check": func(context.Context, gate.StageOutput) (gate.GateResult, error) {
			return gate.GateResult{Passed: true}, cause
		},
	})
	var evaluation *gate.EvaluationError
	if err == nil || !errors.As(err, &evaluation) || evaluation != cause || got.Accepted {
		t.Fatalf("typed refusal lost: result=%+v err=%v recovered=%v", got, err, evaluation)
	}
}
