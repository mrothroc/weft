package runtimeinit

import (
	"context"
	"errors"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/storage"
	"wefthq.dev/weft/plugins/weft-local/workflows"
)

// enteredDesignStatusLogStore is a minimal storage.StatusLogStore stub that
// returns a single needs_design transition, used by the reviewResult
// fail-closed regression test.
type enteredDesignStatusLogStore struct{}

func (e *enteredDesignStatusLogStore) CreateStatusTransition(_ context.Context, _ model.CreateStatusTransition) (*model.StatusTransition, error) {
	return &model.StatusTransition{}, nil
}

func (e *enteredDesignStatusLogStore) ListStatusTransitions(_ context.Context, filter storage.StatusLogFilter) ([]model.StatusTransition, error) {
	return []model.StatusTransition{
		{TaskID: filter.TaskID, ToStatus: string(model.TaskStatusNeedsDesign)},
	}, nil
}

func TestInitRuntimeGatesRequiresInputs(t *testing.T) {
	if err := initRuntimeGates(nil, "software-engineering"); err == nil || !strings.Contains(err.Error(), "gate registry is required") {
		t.Fatalf("initRuntimeGates(nil, process) error = %v, want missing registry error", err)
	}

	registry := process.NewGateRegistry()
	if err := initRuntimeGates(registry, ""); err == nil || !strings.Contains(err.Error(), "process name is required") {
		t.Fatalf("initRuntimeGates(registry, empty) error = %v, want missing process name error", err)
	}
}

func TestInitRuntimeGatesRegistersWeftLocalGates(t *testing.T) {
	registry := process.NewGateRegistry()
	processName := "software-engineering"

	if err := initRuntimeGates(registry, processName); err != nil {
		t.Fatalf("initRuntimeGates: %v", err)
	}

	for _, gateName := range []string{
		"structural",
		"design_review",
		"static",
		"generated-client",
		"code_review",
		"completeness",
		"design-coverage",
		"plan_review",
		"build-test",
	} {
		if !registry.HasGate(processName, gateName) {
			t.Fatalf("registry missing gate %q for process %q", gateName, processName)
		}
	}

	if !registry.HasGate("release-lifecycle", "release_shipped") {
		t.Fatal(`registry missing gate "release_shipped" for process "release-lifecycle"`)
	}
	if !registry.HasGate("design-lifecycle", "design_review_clean") {
		t.Fatal(`registry missing gate "design_review_clean" for process "design-lifecycle"`)
	}
	if !registry.HasGate("escalation-lifecycle", "escalation_resolution_complete") {
		t.Fatal(`registry missing gate "escalation_resolution_complete" for process "escalation-lifecycle"`)
	}

	designFactory, err := registry.LookupGateInFamily("design", "design-lifecycle", "design_review_clean")
	if err != nil {
		t.Fatalf("LookupGateInFamily(design, design-lifecycle, design_review_clean): %v", err)
	}
	if designFactory == nil {
		t.Fatal("LookupGateInFamily(design, design-lifecycle, design_review_clean): returned nil factory")
	}

	factory, err := registry.LookupGateInFamily("release", "release-lifecycle", "release_shipped")
	if err != nil {
		t.Fatalf("LookupGateInFamily(release, release-lifecycle, release_shipped): %v", err)
	}
	if factory == nil {
		t.Fatal("LookupGateInFamily(release, release-lifecycle, release_shipped): returned nil factory")
	}

	escalationFactory, err := registry.LookupGateInFamily("escalation", "escalation-lifecycle", "escalation_resolution_complete")
	if err != nil {
		t.Fatalf("LookupGateInFamily(escalation, escalation-lifecycle, escalation_resolution_complete): %v", err)
	}
	if escalationFactory == nil {
		t.Fatal("LookupGateInFamily(escalation, escalation-lifecycle, escalation_resolution_complete): returned nil factory")
	}

	if _, err := registry.LookupGateInFamily("design", processName, "design_review_clean"); err == nil {
		t.Fatal("LookupGateInFamily(design, software-engineering, design_review_clean): expected scoped lookup miss")
	}
}

func TestInitRuntimeGatesRegistersReviewAggregatesForProcess(t *testing.T) {
	registry := process.NewGateRegistry()
	processName := "software-engineering-test"

	if err := initRuntimeGates(registry, processName); err != nil {
		t.Fatalf("initRuntimeGates: %v", err)
	}

	for _, gateName := range []string{"design_review", "plan_review", "code_review"} {
		if !registry.HasGate(processName, gateName) {
			t.Fatalf("registry missing aggregate gate %q for process %q", gateName, processName)
		}
	}
}

func TestInitRuntimeGatesCoversSoftwareEngineeringDeterministicGates(t *testing.T) {
	registry := process.NewGateRegistry()
	processName := "software-engineering"

	if err := initRuntimeGates(registry, processName); err != nil {
		t.Fatalf("initRuntimeGates: %v", err)
	}

	def, err := process.ParseProcessYAML(workflows.MustRead("software-engineering"))
	if err != nil {
		t.Fatalf("ParseProcessYAML(software-engineering): %v", err)
	}

	for gateName, cfg := range def.Gates {
		for _, deterministic := range cfg.Deterministic {
			if !registry.HasGate(processName, deterministic) {
				t.Fatalf("gate %q deterministic check %q has no registered factory", gateName, deterministic)
			}
		}
	}
}

// TestApprovedDesignIfRequired_FailsClosedOnNilStatusLog is a regression test
// for the precondition that returned nil when stores.statusLog was missing,
// silently disabling design-approval enforcement under misconfiguration — a
// security-adjacent fail-open in a gate that must be fail-closed. The fix
// matches the sibling precondition pattern (reviewResult, release) which
// already returned a descriptive error wrapping model.ErrInvalid.
func TestApprovedDesignIfRequired_FailsClosedOnNilStatusLog(t *testing.T) {
	check := approvedDesignIfRequired(preconditionStores{}) // statusLog == nil

	err := check(context.Background(), process.TransitionSubject{ID: "task-nil-storelog", Status: "in_progress"})
	if err == nil {
		t.Fatal("expected fail-closed error when statusLog store is nil, got nil")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected error to wrap model.ErrInvalid, got: %v", err)
	}
	if got := err.Error(); !strings.Contains(got, "status log store is unavailable") {
		t.Errorf("error %q does not describe the missing-store cause", got)
	}
	if got := err.Error(); !strings.Contains(got, "task-nil-storelog") {
		t.Errorf("error %q does not name the affected task", got)
	}
}

// TestApprovedDesignIfRequired_FailsClosedOnNilReviewResultStore is a
// regression test confirming the sibling reviewResult fail-closed branch also
// wraps model.ErrInvalid. A task that entered design must not be allowed to
// proceed when the review result store is missing.
func TestApprovedDesignIfRequired_FailsClosedOnNilReviewResultStore(t *testing.T) {
	check := approvedDesignIfRequired(preconditionStores{
		statusLog: &enteredDesignStatusLogStore{},
		// reviewResult intentionally nil.
	})

	err := check(context.Background(), process.TransitionSubject{ID: "task-nil-reviewstore", Status: "in_progress"})
	if err == nil {
		t.Fatal("expected fail-closed error when reviewResult store is nil for a design-required task, got nil")
	}
	if !errors.Is(err, model.ErrInvalid) {
		t.Errorf("expected error to wrap model.ErrInvalid, got: %v", err)
	}
	if got := err.Error(); !strings.Contains(got, "review result store is unavailable") {
		t.Errorf("error %q does not describe the missing-store cause", got)
	}
}

func TestTaskPreconditionEvaluator_FailsClosedOnNilDefinitions(t *testing.T) {
	evaluate := NewTaskPreconditionEvaluator(nil, nil)
	if evaluate == nil {
		t.Fatal("missing definitions must yield a refusing evaluator")
	}
	task := &model.Task{ID: "missing-definitions", Status: model.TaskStatusClaimed}
	err := evaluate(context.Background(), task, model.TaskStatusClaimed, model.TaskStatusInProgress)
	if !errors.Is(err, model.ErrInvalid) {
		t.Fatalf("missing definitions must wrap ErrInvalid, got %v", err)
	}
	for _, want := range []string{"process definition lookup unavailable", "claimed -> in_progress", task.ID} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not name %q", err, want)
		}
	}
}
