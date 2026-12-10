// Package designtransition is the one runner for design status transitions.
// Every entry point that changes a design's status asks it whether the
// design-lifecycle gates bound to that edge accept the change, and maps the
// typed refusals below onto its own error envelope.
package designtransition

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/transition"
	"wefthq.dev/weft/plugins/weft-local/internal/designapproval"
	"wefthq.dev/weft/plugins/weft-local/internal/gates"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

var (
	lifecycleOnce sync.Once
	lifecycleDef  *process.ProcessDefinition
	lifecycleSM   *process.StateMachine
	lifecycleErr  error
)

// Lifecycle returns the parsed design lifecycle and its state machine.
func Lifecycle() (*process.ProcessDefinition, *process.StateMachine, error) {
	lifecycleOnce.Do(func() {
		lifecycleDef, lifecycleErr = process.ParseProcessYAML(workflows.MustRead(model.DesignProcessName))
		if lifecycleErr == nil {
			lifecycleSM = process.NewStateMachine(lifecycleDef)
		}
	})
	return lifecycleDef, lifecycleSM, lifecycleErr
}

// Failure reports that the gates could not be evaluated at all. Stage is
// "load workflow" or "execute".
type Failure struct {
	Stage string
	Err   error
}

func (e *Failure) Error() string {
	return fmt.Sprintf("design transition gate failed to %s: %v", e.Stage, e.Err)
}
func (e *Failure) Unwrap() error { return e.Err }

// Blocked reports that a bound gate refused the transition.
type Blocked struct {
	DesignID   string
	To         string
	Violations []gate.Violation
}

func (e *Blocked) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "design %s cannot transition to %s: %d gate violation(s):\n", e.DesignID, e.To, len(e.Violations))
	for i, v := range e.Violations {
		fmt.Fprintf(&b, "  %d. [%s/%s] %s\n", i+1, v.Severity, v.Type, v.Description)
	}
	return b.String()
}

// Run evaluates the gates the design lifecycle binds to current.Status -> to.
// It returns nil when they accept, *Blocked when one refuses, *Failure when
// they cannot be evaluated, and the approval resolver's own error unchanged.
// Legality of the edge is the caller's question; an edge with no bound gate
// is accepted without reading approval evidence.
func Run(ctx context.Context, ports designapproval.Ports, current *model.Design, to string) error {
	def, _, err := Lifecycle()
	if err != nil {
		return &Failure{Stage: "load workflow", Err: err}
	}
	return run(ctx, def, ports, current, to)
}

func run(ctx context.Context, def *process.ProcessDefinition, ports designapproval.Ports, current *model.Design, to string) error {
	if len(transition.BoundGates(def, current.Status, to)) == 0 {
		return nil
	}
	evidence, err := Evidence(ctx, ports, current)
	if err != nil {
		return err
	}
	res, err := transition.Run(ctx, def, current.Status, to, evidence, gateFuncs())
	if err != nil {
		return &Failure{Stage: "execute", Err: err}
	}
	if res.Accepted {
		return nil
	}
	return &Blocked{DesignID: current.ID, To: to, Violations: res.Violations}
}

// Evidence resolves approval for the exact design being transitioned.
func Evidence(ctx context.Context, ports designapproval.Ports, current *model.Design) (gate.StageOutput, error) {
	approval, err := designapproval.ResolveDesign(ctx, ports, current)
	if err != nil {
		return gate.StageOutput{}, err
	}
	return gate.StageOutput{Data: gates.DesignPermissionInput(current.ID, approval)}, nil
}

func gateFuncs() map[string]transition.GateFunc {
	return map[string]transition.GateFunc{"design_review_clean": ReviewCleanGate}
}

// ReviewCleanGate adapts the design_review_clean gate to transition evidence.
func ReviewCleanGate(ctx context.Context, evidence gate.StageOutput) (gate.GateResult, error) {
	input, ok := evidence.Data.(gates.DesignApprovalInput)
	if !ok {
		return gate.GateResult{}, fmt.Errorf("design review clean gate: expected DesignApprovalInput, got %T", evidence.Data)
	}
	return gates.NewDesignReviewCleanGate().Check(ctx, gate.StageOutput{Data: input})
}
