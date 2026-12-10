package cli_lifecycle

import (
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/testfixture"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestCLI_DesignsOperatorOverride(t *testing.T) {
	db := e2eutil.TestDB(t)
	run := func(args ...string) string { return e2eutil.MustRunCLI(t, db, args...) }
	project := e2eutil.ExtractID(t, run("projects", "create", "--name", "design override project"))
	task := e2eutil.ExtractID(t, run("tasks", "create", "--project-id", project, "--name", "design override task", "--needs-design"))
	design := createDesignForTask(t, db, task)
	before := run("designs", "get", design)
	beforeHistory := run("tasks", "list_status_history", "--task-id", task)
	update := []string{"designs", "update", design, "--status", "approved"}
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"implicit default", nil},
		{"missing approver", []string{"--override-reason", "review unavailable"}},
		{"blank approver", []string{"--approver", " ", "--override-reason", "review unavailable"}},
		{"missing reason", []string{"--approver", "operator"}},
		{"historical sentinel", []string{"--approver", "system:mcp-update", "--override-reason", "review unavailable"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, stderr, err := e2eutil.RunCLI(t, db, append(update, tc.args...)...)
			if err == nil {
				t.Fatalf("unaudited CLI update unexpectedly succeeded: %s", out)
			}
			for _, want := range []string{"weft designs review --task-id", "designs attest", "--approver", "--override-reason"} {
				if !strings.Contains(out+stderr, want) {
					t.Fatalf("missing %q in CLI refusal: %s %s", want, out, stderr)
				}
			}
			if got := run("designs", "get", design); got != before {
				t.Fatalf("refused update modified design: %s -> %s", before, got)
			}
			if got := run("tasks", "list_status_history", "--task-id", task); got != beforeHistory {
				t.Fatalf("refused update modified task history: %s -> %s", beforeHistory, got)
			}
		})
	}
	if t.Failed() {
		return
	}
	task = e2eutil.ExtractID(t, run("tasks", "create", "--project-id", project, "--name", "audited override", "--needs-design"))
	design = createDesignForTask(t, db, task)
	approved := []string{"designs", "update", design, "--status", "approved", "--approver", "operator", "--override-reason", "review unavailable"}
	var receipt string
	assertOverride := func(label, output string) {
		t.Helper()
		for _, want := range []string{`"approval_source":"operator_override"`, `"approval_valid":true`, `"approved_by":"operator"`, `"reason":"review unavailable"`, `"operator_principal":"uid:`} {
			if !strings.Contains(output, want) {
				t.Fatalf("%s missing %s in %s", label, want, output)
			}
		}
		if strings.Contains(output, `"reviewed_at"`) {
			t.Fatalf("%s recorded override as review: %s", label, output)
		}
		if label == "update" {
			var result struct {
				Override struct {
					ID string `json:"id"`
				} `json:"operator_override"`
			}
			if err := json.Unmarshal([]byte(output), &result); err != nil || result.Override.ID == "" {
				t.Fatalf("missing override receipt: %s (%v)", output, err)
			}
			receipt = result.Override.ID
		}
		if !strings.Contains(output, receipt) {
			t.Fatalf("%s did not return receipt %s: %s", label, receipt, output)
		}
	}
	assertOverride("update", run(approved...))
	assertOverride("retry", run(approved...))
	assertOverride("get", run("designs", "get", design))
	assertOverride("list", run("designs", "list", "--project-id", project, "--task-id", task, "--status", "approved", "--json"))
	assertOverride("get by task", run("designs", "get_by_task", "--task-id", task))
	status := run("designs", "status", "--task-id", task)
	assertOverride("status", status)
	if !strings.Contains(status, `"structural_review":null`) || !strings.Contains(status, `"attestation":null`) {
		t.Fatalf("unexpected review evidence: %s", status)
	}
	run("tasks", "claim", task, "--agent-id", "e2e-cli-design-author")
	run("tasks", "update", task, "--status", "in_progress")
	run("tasks", "complete", task, "--agent-id", "e2e-cli-design-author", "--summary", "completed under audited design override")
	history := run("tasks", "list_status_history", "--task-id", task)
	if strings.Count(history, `"approval_source":"operator_override"`) != 2 || strings.Count(history, `"receipt_id":"`+receipt+`"`) != 2 {
		t.Fatalf("work entry and completion did not record the override receipt: %s", history)
	}

	controlTask := e2eutil.ExtractID(t, run("tasks", "create", "--project-id", project, "--name", "independent review control", "--needs-design"))
	controlDesign := e2eutil.ExtractID(t, run(testfixture.DesignFlags([]string{"designs", "create", "--task-id", controlTask, "--agent-id", "author"}, reviewedControlDesign)...))
	var review struct {
		ID string `json:"structural_review_id"`
	}
	if out := run("designs", "review", "--task-id", controlTask); json.Unmarshal([]byte(out), &review) != nil || review.ID == "" {
		t.Fatalf("structural receipt missing: %s", out)
	}
	run("designs", "attest", "--task-id", controlTask, "--structural-review-id", review.ID, "--reviewer-id", "reviewer", "--reviewer-kind", "human", "--verdict", "APPROVED")
	control := run("designs", "get", controlDesign)
	if !strings.Contains(control, `"approval_source":"design_review_attestation"`) || !strings.Contains(control, `"operator_override":null`) {
		t.Fatalf("independent review lost its distinct approval source: %s", control)
	}
}

const reviewedControlDesign = `<problem_analysis>Keep the existing widget small. Constraint: no new dependencies. Assumption: the store is available. Requirement: a narrow public interface.</problem_analysis>
<proposed_solution>Build the widget behind a narrow interface. <alternatives_considered>Buy a widget, rejected on cost.</alternatives_considered></proposed_solution>
<technical_decisions>Use the standard library only. Trade-off: fewer features in exchange for zero dependencies.</technical_decisions>
<implementation_plan><phases>Phase 1 define the interface. Phase 2 implement it. Phase 3 add tests.</phases> Deliverable: a working widget.</implementation_plan>
<testing_strategy>Unit tests per interface method and one integration test.</testing_strategy>
<risk_assessment>Risk: scope creep. Mitigation: fix the interface before implementation starts.</risk_assessment>`
