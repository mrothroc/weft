package worker

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/process"
)

// WorkflowRange names exact states. End is an arrival boundary, excluding its work.
type WorkflowRange struct{ Entry, End string }

// RangeError describes a preflight refusal without admitting any execution effect.
type RangeError struct {
	Reason              string
	ProcessName         string
	Entry, End, Current string
	ValidStates         []string
}

func (e *RangeError) Error() string {
	return fmt.Sprintf("%s: range %q..%q process=%q current=%q valid states=%v", e.Reason, e.Entry, e.End, e.ProcessName, e.Current, e.ValidStates)
}

func ParseWorkflowRange(token string) (WorkflowRange, error) {
	parts := strings.Split(token, "..")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" || strings.TrimSpace(parts[0]) != parts[0] || strings.TrimSpace(parts[1]) != parts[1] {
		return WorkflowRange{}, &RangeError{Reason: "RANGE_SYNTAX_INVALID"}
	}
	r := WorkflowRange{Entry: parts[0], End: parts[1]}
	if r.Entry == r.End {
		return WorkflowRange{}, &RangeError{Reason: "RANGE_SAME_ENDPOINT", Entry: r.Entry, End: r.End}
	}
	return r, nil
}

// WorkflowRangePlan contains the unique forward corridor, including both endpoints.
// Revision edges are declared edges whose target dominates their source.
type WorkflowRangePlan struct {
	Import      *executor.ImportRequest `json:",omitempty"`
	Range       WorkflowRange
	States      []string
	ValidStates []string
}

func CompileWorkflowRange(def *process.ProcessDefinition, r WorkflowRange) (*WorkflowRangePlan, error) {
	refusal := &RangeError{Entry: r.Entry, End: r.End}
	if def == nil {
		refusal.Reason = "RANGE_WORKFLOW_REQUIRED"
		return nil, refusal
	}
	refusal.ProcessName = def.Name
	for name := range def.States {
		refusal.ValidStates = append(refusal.ValidStates, name)
	}
	sort.Strings(refusal.ValidStates)
	path, err := process.ForwardCorridor(def, r.Entry, r.End)
	if err != nil {
		var graph *process.ForwardCorridorError
		if !errors.As(err, &graph) {
			return nil, err
		}
		switch graph.Reason {
		case process.ForwardCorridorEndpointUnknown:
			refusal.Reason = "RANGE_ENDPOINT_UNKNOWN"
		case process.ForwardCorridorSameEndpoint:
			refusal.Reason = "RANGE_SAME_ENDPOINT"
		case process.ForwardCorridorInverted:
			refusal.Reason = "RANGE_INVERTED"
		case process.ForwardCorridorAmbiguous:
			refusal.Reason = "RANGE_AMBIGUOUS"
		default:
			refusal.Reason = "RANGE_NOT_CONTIGUOUS"
		}
		return nil, refusal
	}
	// Execution may arrive at End, but must not traverse a terminal or handler
	// before it. The shared graph helper deliberately leaves that policy to callers.
	for _, name := range path[:len(path)-1] {
		state := def.States[name]
		if state.Terminal || state.EscalationHandler != "" {
			refusal.Reason = "RANGE_NOT_CONTIGUOUS"
			return nil, refusal
		}
	}
	return &WorkflowRangePlan{Range: r, States: path, ValidStates: append([]string(nil), refusal.ValidStates...)}, nil
}

// SetWorkflowRange captures the admitted corridor; subsequent caller mutation
// cannot change an invocation's execution boundary.
func (w *WorkflowRunner) SetWorkflowRange(plan *WorkflowRangePlan) {
	if plan == nil {
		w.rangePlan = nil
		return
	}
	copy := *plan
	if plan.Import != nil {
		request := *plan.Import
		copy.Import = &request
	}
	copy.States = slices.Clone(plan.States)
	copy.ValidStates = slices.Clone(plan.ValidStates)
	w.rangePlan = &copy
}
func (w *WorkflowRunner) rangeTarget(target string) string {
	if w.rangePlan != nil {
		return w.rangePlan.Range.End
	}
	return target
}
func (w *WorkflowRunner) admitWorkflowRange(ctx context.Context, lease *executor.TaskLease) error {
	if w.rangePlan == nil {
		return nil
	}
	if lease.Workflow.ProcessYAML == "" {
		return &RangeError{Reason: "RANGE_WORKFLOW_REQUIRED"}
	}
	def, err := resolveProcessDefinition(ctx, "", lease.Workflow)
	if err != nil {
		return err
	}
	plan, err := CompileWorkflowRange(def, w.rangePlan.Range)
	if err != nil {
		return err
	}
	if !slices.Equal(plan.States, w.rangePlan.States) || lease.Workflow.StartState != plan.Range.Entry {
		return &RangeError{Reason: "RANGE_START_MISMATCH", Entry: plan.Range.Entry, End: plan.Range.End, Current: lease.Workflow.StartState}
	}
	if w.rangePlan.Import != nil {
		request := *w.rangePlan.Import
		if w.runStates == nil || request.TargetRunID != lease.Run.RunID || request.SourceRunID != lease.Run.PredecessorRunID {
			return executor.ErrContinuityBindingMismatch
		}
		if _, err := w.runStates.Import(ctx, request); err != nil {
			return &executor.RunStateRecoveryError{Err: err}
		}
	}
	if w.runStates != nil {
		state, err := w.runStates.Load(ctx, lease.Run.RunID)
		if errors.Is(err, executor.ErrRunStateNotFound) {
			_, err = w.runStates.Apply(ctx, 0, executor.RunStateMutation{Kind: "init"})
		} else if err == nil && state.Revision == 0 {
			return executor.ErrContinuityBindingMismatch
		}
		if err != nil {
			return &executor.RunStateRecoveryError{Err: err}
		}
	}
	return nil
}
func (w *WorkflowRunner) checkRangeEntry(ctx context.Context, lease *executor.TaskLease, workspace *executor.Workspace, def *process.ProcessDefinition, from, to string) error {
	if w.rangePlan == nil || from == "" {
		return nil
	}
	a, b := slices.Index(w.rangePlan.States, from), slices.Index(w.rangePlan.States, to)
	if a >= 0 && b >= 0 && slices.Contains(def.Transitions[from], to) {
		return nil
	}
	// Existing failure terminals and escalation handlers retain their non-success
	// semantics. They never manufacture scoped completion.
	if state, ok := def.States[to]; ok && ((state.Terminal && state.TerminalKind == process.TerminalKindFailure) || state.EscalationHandler != "") {
		return nil
	}
	return w.escalateForHumanReview(ctx, lease, workspace, from, "", "RANGE_REVISION_OUTSIDE", "RANGE_REVISION_OUTSIDE", nil, nil)
}

func selectWorkflowPredecessor(def *process.ProcessDefinition, work map[string]bool, plan *WorkflowRangePlan, from string) string {
	if plan == nil {
		return findPreviousWorkState(def, work, from)
	}
	// A rejection rewinds to the nearest admitted predecessor, never to a later
	// work state that happens to declare a revision edge into this state.
	for i := slices.Index(plan.States, from) - 1; i >= 0; i-- {
		state := plan.States[i]
		if isWorkPredecessor(def, work, state, from) {
			return state
		}
	}
	return ""
}
