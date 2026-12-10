package runtimegates

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	coreGate "wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	acceptancegate "wefthq.dev/weft/plugins/weft-local/internal/gates/acceptance"
	"wefthq.dev/weft/plugins/weft-local/review"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// fakeVerifier is a counting/canned-result acceptancegate.Verifier for
// the runner tests. It records the StochasticInput it was last called
// with so assertions can inspect what the runner forwards.
type fakeVerifier struct {
	calls     atomic.Int32
	lastInput acceptancegate.StochasticInput
	findings  []review.Finding
	usage     *acceptancegate.Usage
	err       error
}

func (f *fakeVerifier) Verify(_ context.Context, in acceptancegate.StochasticInput) ([]review.Finding, *acceptancegate.Usage, error) {
	f.calls.Add(1)
	f.lastInput = in
	return f.findings, f.usage, f.err
}

// nonemptyDiffRoot returns a git fixture whose workspace has an
// uncommitted change so collectTouchedPaths returns a non-empty slice.
func nonemptyDiffRoot(t *testing.T) string {
	t.Helper()
	root := newGitRoot(t)
	if err := os.WriteFile(filepath.Join(root, "internal", "foo.go"), []byte("package internal\n"), 0o644); err != nil {
		// Create the dir first.
		if mkErr := os.MkdirAll(filepath.Join(root, "internal"), 0o755); mkErr != nil {
			t.Fatalf("mkdir: %v", mkErr)
		}
		if err := os.WriteFile(filepath.Join(root, "internal", "foo.go"), []byte("package internal\n"), 0o644); err != nil {
			t.Fatalf("write foo.go: %v", err)
		}
	}
	return root
}

func TestAcceptanceCheckGateRunner_FlagOff_DeterministicOnly(t *testing.T) {
	root := nonemptyDiffRoot(t)
	verifier := &fakeVerifier{}
	// No WithStochasticVerifier call: stochasticEnabled stays false.
	runner := NewAcceptanceCheckGateRunner(root)

	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{
		Data: coreworker.WorkflowGateInput{
			Root:       root,
			Acceptance: "the API returns 200 for valid requests",
			TaskID:     "task-1",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !gr.IsNotApplicable() || gr.EvaluationSkipped || gr.IsEvaluatedPass() {
		t.Fatalf("expected deterministic advancement without evaluated acceptance evidence, got %+v", gr)
	}
	if got := verifier.calls.Load(); got != 0 {
		t.Fatalf("expected 0 verifier calls when flag off, got %d", got)
	}
}

func TestAcceptanceCheckGateRunner_FlagOn_EmptyAC_NoOp(t *testing.T) {
	root := nonemptyDiffRoot(t)
	verifier := &fakeVerifier{}
	runner := NewAcceptanceCheckGateRunner(root).WithStochasticVerifier(verifier)

	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{
		Data: coreworker.WorkflowGateInput{Root: root, Acceptance: ""},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !gr.IsNotApplicable() || gr.EvaluationSkipped || gr.IsEvaluatedPass() {
		t.Fatalf("expected advancement without evaluated acceptance evidence with empty AC, got %+v", gr)
	}
	if got := verifier.calls.Load(); got != 0 {
		t.Fatalf("expected 0 verifier calls with empty AC, got %d", got)
	}
}

func TestAcceptanceCheckGateRunner_FlagOn_BehavioralAC_Approved(t *testing.T) {
	root := nonemptyDiffRoot(t)
	verifier := &fakeVerifier{
		findings: nil, // approved → no findings.
	}
	runner := NewAcceptanceCheckGateRunner(root).WithStochasticVerifier(verifier)

	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{
		Data: coreworker.WorkflowGateInput{
			Root:       root,
			Acceptance: "the API responds with 200 for valid requests",
			TaskID:     "task-2",
			Title:      "behavioral approval test",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !gr.Passed || !gr.IsEvaluatedPass() || !strings.Contains(gr.Reason, "Behavioral acceptance criteria were evaluated.") || !strings.Contains(gr.Reason, "nothing checked by the path check") {
		t.Fatalf("expected evaluated behavioral approval with path scope disclosed, got %+v", gr)
	}
	if got := verifier.calls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 verifier call, got %d", got)
	}
	if verifier.lastInput.TaskID != "task-2" {
		t.Fatalf("verifier did not receive task_id: %+v", verifier.lastInput)
	}
	if !strings.Contains(verifier.lastInput.AcceptanceCriteria, "200") {
		t.Fatalf("verifier did not receive AC: %+v", verifier.lastInput)
	}
	if len(verifier.lastInput.TouchedPaths) == 0 {
		t.Fatalf("verifier did not receive touched paths: %+v", verifier.lastInput)
	}
}

func TestAcceptanceCheckGateRunner_FlagOn_BehavioralAC_NeedsRevision(t *testing.T) {
	root := nonemptyDiffRoot(t)
	verifier := &fakeVerifier{
		findings: []review.Finding{{
			Severity:    "CRITICAL",
			Category:    "completion_evidence",
			Message:     "diff does not implement the AC: no handler returns a 200 response",
			ActionClass: "MUST_FIX",
		}},
	}
	runner := NewAcceptanceCheckGateRunner(root).WithStochasticVerifier(verifier)

	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{
		Data: coreworker.WorkflowGateInput{
			Root:       root,
			Acceptance: "the API returns 200 on success",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gr.Passed {
		t.Fatalf("expected Passed=false on stochastic NEEDS_REVISION, got %+v", gr)
	}
	if got := verifier.calls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 verifier call, got %d", got)
	}
	if len(gr.Violations) == 0 || !strings.Contains(gr.Violations[0].Description, "no handler returns a 200") {
		t.Fatalf("expected violation from stochastic finding, got %+v", gr.Violations)
	}
}

func TestAcceptanceCheckGateRunner_VerifierErrorPropagates(t *testing.T) {
	root := nonemptyDiffRoot(t)
	cause := &coreGate.EvaluationError{Reason: "provider_error", Err: errors.New("unavailable")}
	runner := NewAcceptanceCheckGateRunner(root).WithStochasticVerifier(&fakeVerifier{err: cause})
	input := coreworker.WorkflowGateInput{Root: root, Acceptance: "the API returns 200 on success"}
	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{Data: input})
	if !errors.Is(err, cause) || gr != nil {
		t.Fatalf("RunLocal result=%+v err=%v", gr, err)
	}
	cr, handled, err := runner.AsLocalGateFunc()(context.Background(), "acceptance_check", input)
	if !errors.Is(err, cause) || !handled || cr != nil {
		t.Fatalf("AsLocal result=%+v handled=%v err=%v", cr, handled, err)
	}
}
func TestStochasticACVerifierMissingProvider(t *testing.T) {
	_, _, err := NewStochasticACVerifier(nil).Verify(context.Background(), acceptancegate.StochasticInput{})
	if got := coreGate.ClassifyEvaluationError(context.Background(), err); got != "provider_unavailable" {
		t.Fatalf("got %q: %v", got, err)
	}
}

// TestAcceptanceCheckGateRunner_DeterministicGateError_HumanDecision pins
// the OTHER error branch in runChecks: when the deterministic gate's
// Check itself returns an error (e.g. no resolvable workspace root), the
// emitted INFO finding must be classified HUMAN_DECISION, not AUTO_FIX,
// for the same reason as the verifier-error branch — a gate-execution
// failure is an infrastructure error the agent cannot AUTO_FIX. Empty
// Root with no projectRoot fallback makes AcceptanceCheckGate.Check
// return "workspace root is required".
func TestAcceptanceCheckGateRunner_DeterministicGateError_HumanDecision(t *testing.T) {
	runner := NewAcceptanceCheckGateRunner("") // no projectRoot fallback
	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{
		Data: coreworker.WorkflowGateInput{
			Root:       "", // forces AcceptanceCheckGate.Check to error
			Acceptance: "anything",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Fail-open: the INFO finding is non-blocking, so the gate passes.
	if !gr.Passed {
		t.Fatalf("expected Passed=true on gate-execution error (fail-open), got %+v", gr)
	}
	assertActionClass(t, gr, "environment", "HUMAN_DECISION")
}

// assertActionClass asserts that the violation whose Type==category has
// a parallel Annotation carrying the expected ActionClass. The runner
// builds Annotations[i] in lockstep with Violations[i].
func assertActionClass(t *testing.T, gr *coreGate.GateResult, category, wantActionClass string) {
	t.Helper()
	if len(gr.Annotations) != len(gr.Violations) {
		t.Fatalf("annotations (%d) and violations (%d) must be parallel", len(gr.Annotations), len(gr.Violations))
	}
	for i, v := range gr.Violations {
		if v.Type != category {
			continue
		}
		pol, ok := gr.Annotations[i].(workflow.ViolationPolicy)
		if !ok {
			t.Fatalf("violation %q annotation is %T, want workflow.ViolationPolicy", category, gr.Annotations[i])
		}
		if pol.ActionClass != wantActionClass {
			t.Fatalf("violation %q ActionClass = %q, want %q", category, pol.ActionClass, wantActionClass)
		}
		return
	}
	t.Fatalf("no violation with Type=%q found in %+v", category, gr.Violations)
}

func TestAcceptanceCheckGateRunner_FlagOn_StructuralAC_StrongSignal_SkipsVerifier(t *testing.T) {
	// Strong-signal case: AC names a file, the file is touched, the
	// deterministic gate approves with confidence, and the cost guard
	// keeps us off the LLM path.
	root := newGitRoot(t)
	if err := os.MkdirAll(filepath.Join(root, "internal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "internal", "foo.go"), []byte("package internal\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	verifier := &fakeVerifier{}
	runner := NewAcceptanceCheckGateRunner(root).WithStochasticVerifier(verifier)
	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{
		Data: coreworker.WorkflowGateInput{
			Root:       root,
			Acceptance: "update internal/foo.go so it returns 200",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !gr.Passed {
		t.Fatalf("expected Passed=true on strong-signal deterministic approval, got %+v", gr)
	}
	if got := verifier.calls.Load(); got != 0 {
		t.Fatalf("expected 0 verifier calls on strong signal, got %d", got)
	}
}

func TestAcceptanceCheckGateRunner_FlagOn_DeterministicReject_SkipsVerifier(t *testing.T) {
	// Empty diff → deterministic rejects. Verifier must NOT run; the
	// stochastic verifier escalates approvals only.
	root := newGitRoot(t)
	verifier := &fakeVerifier{}
	runner := NewAcceptanceCheckGateRunner(root).WithStochasticVerifier(verifier)
	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{
		Data: coreworker.WorkflowGateInput{
			Root:       root,
			Acceptance: "the API returns 200 on success",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gr.Passed {
		t.Fatalf("expected Passed=false on empty diff, got %+v", gr)
	}
	if got := verifier.calls.Load(); got != 0 {
		t.Fatalf("expected 0 verifier calls on deterministic reject, got %d", got)
	}
}
