package sharedtasks_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/sharedtasks"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	shared "wefthq.dev/weft/plugins/weft-local/sharedhandlers/tasks"
)

// completionTargetHandler wires the sharedtasks adapter over a real SQLite
// project store and a resolver carrying exactly one process definition, so
// CompletionTarget is evaluated against a state machine the test fully
// controls. TransitionCheck is deliberately left unwired: the raw state machine
// is what CompletionTarget consults.
func completionTargetHandler(t *testing.T, processYAML string) (*shared.Handler, string) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	store, err := sqlite.New(filepath.Join(dir, "test.db"), dir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	provider := process.NewProcessProviderFromMap(map[string][]byte{
		"completion-target-test": []byte(processYAML),
	})
	resolver, err := process.NewProcessResolver(ctx, dir, provider)
	if err != nil {
		t.Fatalf("NewProcessResolver: %v", err)
	}
	proj, err := store.CreateProject(ctx, model.CreateProject{
		Name:        "completion target project",
		ProcessName: "completion-target-test",
	})
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	h := sharedtasks.New(sharedtasks.LocalDeps{
		ProjectStore:    store,
		ProcessResolver: resolver,
	})
	return h, proj.ID
}

// Process definitions used below. Each declares its terminals with an explicit
// terminal_kind, which the parser requires and which is the only success/failure
// signal CompletionTarget may read.

// only a failure terminal is legal from the task's current state.
const completionTargetFailureOnlyYAML = `
process:
  name: completion-target-test
  version: "1.0"
  description: "only a failure terminal is reachable"
states:
  - name: working
    executor_action: implement
  - name: aborted
    terminal: true
    terminal_kind: failure
    terminal_order: 0
initial: working
transitions:
  - from: working
    to: [aborted]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`

// no terminal at all is legal from the task's current state.
const completionTargetNoLegalTerminalYAML = `
process:
  name: completion-target-test
  version: "1.0"
  description: "a reachable state with no legal terminal"
states:
  - name: working
    executor_action: implement
  - name: parked
  - name: shipped
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: working
transitions:
  - from: working
    to: [parked, shipped]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`

// a success terminal is legal from the task's current state.
const completionTargetSuccessYAML = `
process:
  name: completion-target-test
  version: "1.0"
  description: "a success terminal is reachable"
states:
  - name: working
    executor_action: implement
  - name: shipped
    terminal: true
    terminal_kind: success
    terminal_order: 0
initial: working
transitions:
  - from: working
    to: [shipped]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`

// The failure terminal is declared FIRST and carries a lower terminal_order,
// so declaration order and terminal_order both point at the failure terminal
// while the success terminal must still win.
const completionTargetFailureListedFirstYAML = `
process:
  name: completion-target-test
  version: "1.0"
  description: "failure terminal declared before the success terminal"
states:
  - name: working
    executor_action: implement
  - name: aborted
    terminal: true
    terminal_kind: failure
    terminal_order: 0
  - name: shipped
    terminal: true
    terminal_kind: success
    terminal_order: 1
initial: working
transitions:
  - from: working
    to: [aborted, shipped]
universal_transitions: []
gate_bindings: []
preconditions: []
gates: {}
`

// TestLocalProcess_CompletionTarget_OnlyFailureTerminalLegalIsRefused pins the
// fail-closed rule: when the only legal terminal from the current state is a
// FAILURE terminal, a successful completion must be REFUSED rather than land the
// task on that failure terminal or fall back to a bare "completed". The error
// must name the state, so an operator can see which state could not reach a
// success terminal.
func TestLocalProcess_CompletionTarget_OnlyFailureTerminalLegalIsRefused(t *testing.T) {
	h, projectID := completionTargetHandler(t, completionTargetFailureOnlyYAML)

	target, err := h.Process.CompletionTarget(context.Background(), &shared.Task{
		ID:        "t1",
		ProjectID: projectID,
		Status:    shared.Status("working"),
	})
	if err == nil {
		t.Fatalf("CompletionTarget = %q, want a refusal: the only legal terminal was a failure terminal", target)
	}
	if !errors.Is(err, shared.ErrInvalid) {
		t.Errorf("CompletionTarget error = %v, want it to wrap shared.ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "working") {
		t.Errorf("CompletionTarget error = %v, want it to name the current state %q", err, "working")
	}
}

// TestLocalProcess_CompletionTarget_NoLegalTerminalIsRefused pins the other half
// of the fail-closed rule: inability to evaluate is not a pass, so with no legal
// terminal the completion is REFUSED, never silently written as "completed".
func TestLocalProcess_CompletionTarget_NoLegalTerminalIsRefused(t *testing.T) {
	h, projectID := completionTargetHandler(t, completionTargetNoLegalTerminalYAML)

	target, err := h.Process.CompletionTarget(context.Background(), &shared.Task{
		ID:        "t2",
		ProjectID: projectID,
		Status:    shared.Status("parked"),
	})
	if err == nil {
		t.Fatalf("CompletionTarget = %q, want a refusal: no terminal was legal from the current state", target)
	}
	if !errors.Is(err, shared.ErrInvalid) {
		t.Errorf("CompletionTarget error = %v, want it to wrap shared.ErrInvalid", err)
	}
	if !strings.Contains(err.Error(), "parked") {
		t.Errorf("CompletionTarget error = %v, want it to name the current state %q", err, "parked")
	}
}

// TestLocalProcess_CompletionTarget_SuccessTerminalIsSelected is the positive
// control: a legal success terminal is still selected, so the refusal rule
// cannot be satisfied by refusing everything.
func TestLocalProcess_CompletionTarget_SuccessTerminalIsSelected(t *testing.T) {
	h, projectID := completionTargetHandler(t, completionTargetSuccessYAML)

	target, err := h.Process.CompletionTarget(context.Background(), &shared.Task{
		ID:        "t3",
		ProjectID: projectID,
		Status:    shared.Status("working"),
	})
	if err != nil {
		t.Fatalf("CompletionTarget: %v", err)
	}
	if string(target) != "shipped" {
		t.Errorf("CompletionTarget = %q, want %q", target, "shipped")
	}
}

// TestLocalProcess_CompletionTarget_PrefersSuccessOverEarlierListedFailure
// guards the ordering defect directly: with both terminals legal and the failure
// terminal declared first (and carrying the lower terminal_order), the success
// terminal must still win. A kind-blind walk in declaration order, or any change
// to the terminal ordering that stops grouping success before failure, fails
// here.
func TestLocalProcess_CompletionTarget_PrefersSuccessOverEarlierListedFailure(t *testing.T) {
	h, projectID := completionTargetHandler(t, completionTargetFailureListedFirstYAML)

	target, err := h.Process.CompletionTarget(context.Background(), &shared.Task{
		ID:        "t4",
		ProjectID: projectID,
		Status:    shared.Status("working"),
	})
	if err != nil {
		t.Fatalf("CompletionTarget: %v", err)
	}
	if string(target) != "shipped" {
		t.Errorf("CompletionTarget = %q, want the success terminal %q even though the failure terminal is declared first", target, "shipped")
	}
}
