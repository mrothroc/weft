package runtimegates

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	coreGate "wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/transition"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	"wefthq.dev/weft/plugins/weft-local/review"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

func TestAcceptanceCheckEvaluationEvidence(t *testing.T) {
	for _, skip := range []bool{true, false} {
		name := "checked_path"
		if skip {
			name = "environment_skip"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			var ac string
			if !skip {
				root = newGitRoot(t)
				ac = "Update docs/guide.md."
				if err := os.Mkdir(filepath.Join(root, "docs"), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(root, "docs", "guide.md"), []byte("changed\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			runner := NewAcceptanceCheckGateRunner(root)
			input := coreworker.WorkflowGateInput{Root: root, Acceptance: ac}
			local, err := runner.RunLocal(t.Context(), "acceptance_check", coreGate.StageOutput{Data: input})
			if err != nil || !local.Passed {
				t.Fatalf("local verdict should approve: %+v, %v", local, err)
			}
			neutral, handled, err := runner.AsLocalGateFunc()(t.Context(), "acceptance_check", input)
			if err != nil || !handled || !neutral.Passed {
				t.Fatalf("neutral verdict should approve: %+v, %v", neutral, err)
			}
			assertEvaluationSkipped(t, local, skip)
			assertEvaluationSkipped(t, neutral, skip)
		})
	}
}

func TestAcceptanceCheckPathEvidence(t *testing.T) {
	const gateName = "acceptance_check"
	for _, tc := range []struct {
		name, ac, reason      string
		passed, notApplicable bool
	}{
		{"checked", "Update src/a.go and src/b.go.", "Compared 2 named paths with the workspace diff; at least one matched by exact path or bare base name.", true, false},
		{"missing", "Update src/missing.go.", "Named paths/bare file names compared: 1. The workspace diff touched none of them by exact path or matching base name.", false, false},
		{"no_paths", "Confirm the existing behavior.", "AC not evaluated. No eligible file paths were named and no behavioral check ran. Workspace changes were confirmed. " + gatecatalog.StandaloneVerdictLabel, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := newGitRoot(t)
			if err := os.Mkdir(filepath.Join(root, "src"), 0700); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"a.go", "b.go"} {
				if err := os.WriteFile(filepath.Join(root, "src", name), []byte("package fixture\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			input := coreworker.WorkflowGateInput{Root: root, Acceptance: tc.ac}
			output := coreGate.StageOutput{Data: input}
			runner := NewAcceptanceCheckGateRunner(root)
			local, err := runner.RunLocal(t.Context(), gateName, output)
			if err != nil || local == nil {
				t.Fatalf("local result missing: %+v, %v", local, err)
			}
			if local.Passed != tc.passed || local.NotApplicable != tc.notApplicable {
				t.Errorf("local passed=%t not_applicable=%t required: %+v", tc.passed, tc.notApplicable, local)
			}
			neutral, handled, err := runner.AsLocalGateFunc()(t.Context(), gateName, input)
			if err != nil || !handled || neutral == nil {
				t.Fatalf("neutral result missing: %+v, %v", neutral, err)
			}
			if neutral.Passed != tc.passed || neutral.NotApplicable != tc.notApplicable {
				t.Errorf("neutral passed=%t not_applicable=%t required: %+v", tc.passed, tc.notApplicable, neutral)
			}
			assertEvaluationSkipped(t, local, false)
			assertEvaluationSkipped(t, neutral, false)
			if local.Reason != neutral.Reason || local.Reason != tc.reason {
				t.Fatalf("reason local=%q neutral=%q want=%q", local.Reason, neutral.Reason, tc.reason)
			}
			if !tc.passed && !tc.notApplicable {
				if len(local.Violations) == 0 || local.Violations[0].Type != "completion_evidence" ||
					!strings.Contains(local.Violations[0].Description, "src/missing.go") ||
					workflow.PolicyAt(local.Annotations, 0).ActionClass != workflow.ActionAutoFix {
					t.Fatalf("missing-path finding or revision policy lost: %+v", local)
				}
			}
			aggregate := coreGate.RunResult{Accepted: true}
			aggregate.Merge(*local)
			var audit executor.GateEvaluationRecord
			audit.ApplyVerdict(&aggregate)
			switch {
			case tc.passed:
				if audit.EvaluatedPass == nil || !*audit.EvaluatedPass || audit.GateReason != tc.reason {
					t.Fatalf("unexpected audit evidence: %+v", audit)
				}
			case tc.notApplicable:
				if audit.Outcome != executor.GateEvaluationOutcomeNotApplicable || audit.EvaluatedPass != nil ||
					audit.Passed || audit.PolicyAction != "continue" || audit.GateReason != tc.reason {
					t.Fatalf("expected a non-passing applicability audit: %+v", audit)
				}
				def := &process.ProcessDefinition{GateBindings: []process.GateBinding{{From: "work", To: "done", Gate: gateName}}}
				result, err := transition.Run(t.Context(), def, "work", "done", output, map[string]transition.GateFunc{
					gateName: func(ctx context.Context, out coreGate.StageOutput) (coreGate.GateResult, error) {
						result, err := runner.RunLocal(ctx, gateName, out)
						if err != nil {
							return coreGate.GateResult{}, err
						}
						return *result, nil
					},
				})
				if err != nil || !result.Accepted || result.HasEvaluatedPass() || !result.AllNotApplicable() ||
					len(result.Violations) != 0 || len(neutral.Violations) != 0 || len(neutral.ViolationAnnotations) != 0 {
					t.Fatalf("expected a transition that continued without acceptance evidence: %+v, %+v, %v", result, neutral, err)
				}
			default:
				if audit.Outcome != executor.GateEvaluationOutcomeRejected {
					t.Fatalf("missing path should be audited as rejected: %+v", audit)
				}
			}
		})
	}
}

func assertEvaluationSkipped(t *testing.T, result any, want bool) {
	t.Helper()
	raw, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	var verdict struct {
		Skipped bool `json:"evaluation_skipped"`
	}
	if err := json.Unmarshal(raw, &verdict); err != nil {
		t.Fatal(err)
	}
	if verdict.Skipped != want {
		t.Fatalf("evaluation_skipped=%t want %t: %s", verdict.Skipped, want, raw)
	}
}

func newGitRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("init\n"), 0o644); err != nil {
		t.Fatalf("seed README: %v", err)
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "main"},
		{"config", "user.email", "test@example.com"},
		{"config", "user.name", "Test"},
		{"add", "."},
		{"commit", "-q", "-m", "init"},
	} {
		c := exec.Command("git", args...)
		c.Dir = root
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com")
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return root
}

func TestAcceptanceCheckGateRunner_RunLocal_RejectsEmptyDiff(t *testing.T) {
	root := newGitRoot(t)
	runner := NewAcceptanceCheckGateRunner(root)
	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{
		Data: coreworker.WorkflowGateInput{Root: root},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gr.Passed {
		t.Fatalf("expected Passed=false on empty diff, got %+v", gr)
	}
	if len(gr.Violations) == 0 {
		t.Fatalf("expected at least one violation, got %+v", gr)
	}
	if !strings.Contains(strings.ToLower(gr.Violations[0].Description), "empty patch") {
		t.Fatalf("expected empty patch message, got %q", gr.Violations[0].Description)
	}
	neutral, handled, err := runner.AsLocalGateFunc()(t.Context(), "acceptance_check", coreworker.WorkflowGateInput{Root: root})
	if err != nil || !handled || neutral == nil || gr.Reason == "" || gr.Reason != neutral.Reason {
		t.Fatalf("local and neutral verdicts disagree: %+v, %+v, %v", gr, neutral, err)
	}
}

func TestAcceptanceCheckGateRunner_RunLocal_LegacyStringPayload(t *testing.T) {
	root := newGitRoot(t)
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("init\nupdated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := NewAcceptanceCheckGateRunner(root)
	// Legacy string payload: must still be honored.
	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{
		Data: root,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !gr.IsNotApplicable() || !strings.HasPrefix(gr.Reason, "AC not evaluated.") {
		t.Fatalf("expected advancement without path evidence for legacy string payload, got %+v", gr)
	}
}

func TestAcceptanceCheckGateRunner_RunLocal_RejectsACFileMissing(t *testing.T) {
	root := newGitRoot(t)
	if err := os.WriteFile(filepath.Join(root, "unrelated.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	runner := NewAcceptanceCheckGateRunner(root)
	gr, err := runner.RunLocal(context.Background(), "acceptance_check", coreGate.StageOutput{
		Data: coreworker.WorkflowGateInput{
			Root:       root,
			Acceptance: "Publish `api/c2-openapi.yaml` as canonical spec.",
		},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gr.Passed {
		t.Fatalf("expected Passed=false when AC file not touched, got %+v", gr)
	}
	if len(gr.Violations) == 0 || !strings.Contains(gr.Violations[0].Description, "api/c2-openapi.yaml") {
		t.Fatalf("expected violation naming missing file, got %+v", gr.Violations)
	}
}

func TestAcceptanceCheckGateRunner_AsLocalGateFunc_FallsThroughOnOtherGate(t *testing.T) {
	runner := NewAcceptanceCheckGateRunner(t.TempDir())
	res, handled, err := runner.AsLocalGateFunc()(context.Background(), "verification", "anything")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if handled {
		t.Fatalf("expected handled=false for unrelated gate, got %+v", res)
	}
}

func TestAcceptanceCheckGateRunner_AsLocalGateFunc_RejectsEmptyDiff(t *testing.T) {
	root := newGitRoot(t)
	runner := NewAcceptanceCheckGateRunner(root)
	res, handled, err := runner.AsLocalGateFunc()(context.Background(), "acceptance_check",
		coreworker.WorkflowGateInput{Root: root})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !handled {
		t.Fatalf("expected handled=true for acceptance_check gate")
	}
	// AsLocalGateFunc returns *coreresult.Result whose Details
	// payload carries the rich review.ReviewResult; decode it to assert
	// disposition.
	rr, decodeErr := review.FromCoreResult(*res)
	if decodeErr != nil {
		t.Fatalf("decode coreresult: %v", decodeErr)
	}
	if rr.Disposition != "NEEDS_REVISION" {
		t.Fatalf("expected NEEDS_REVISION, got %q", rr.Disposition)
	}
}
