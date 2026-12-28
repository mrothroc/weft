//go:build unix

package adhoctest

import (
	"context"
	"errors"
	"fmt"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
)

const BaselineWorkflow = `process: {name: opaque-baseline}
initial: alpha
states:
 - {name: alpha, executor_action: transform, prompt_template: baseline alpha work}
 - {name: beta, executor_action: transform, prompt_template: baseline beta work}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [beta]}
 - {from: beta, to: [omega]}
gate_bindings:
 - {transition: {from: alpha, to: beta}, gate: baseline_alpha, auto: true}
 - {transition: {from: alpha, to: beta}, gate: baseline_aux, auto: true}
 - {transition: {from: beta, to: omega}, gate: baseline_beta, auto: true}
gates: {baseline_alpha: {}, baseline_aux: {}, baseline_beta: {}}
`

type BaselineGates struct{ calls []string }

func (g *BaselineGates) RunGates(_ context.Context, names []string, output gate.StageOutput) (*gate.RunResult, error) {
	input, ok := output.Data.(worker.WorkflowGateInput)
	if !ok || !input.WorkspaceManaged || input.WorkspaceSnapshot == nil {
		return nil, errors.New("baseline gate missing managed workflow input")
	}
	result := &gate.RunResult{Accepted: true}
	for _, name := range names {
		switch name {
		case "baseline_alpha", "baseline_aux", "baseline_beta":
		default:
			return nil, fmt.Errorf("unexpected baseline gate %q", name)
		}
		g.calls = append(g.calls, name)
		result.Merge(gate.GateResult{GateName: name, Passed: true})
	}
	return result, nil
}
