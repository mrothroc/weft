package planning

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

const (
	plAgent                  = "planning-fixture-agent"
	plRunning                = "in_progress"
	plReleaseGetExample      = `releases action=get id="<release_id>"`
	plReleaseReviewExample   = `releases action=review id="<release_id>"`
	plReleaseStartExample    = `releases action=update id="<release_id>" status=` + plRunning
	plReleaseStartCommand    = "releases update --status " + plRunning
	plReleaseNotInProgress   = "release_not_in_progress"
	plReleaseCheckRequired   = "release_check_required"
	plAdditionRequired       = "release_addition_approval_required"
	plAdditionIncomplete     = "release_addition_approval_incomplete"
	plAdditionApprovedByFlag = "--release-addition-approved-by"
	plAdditionReasonFlag     = "--release-addition-reason"
	plOversize               = "release_size_oversize"
	plWSJFOutOfOrder         = "wsjf_out_of_order"
)

// TestPLCapstone follows one planned release through review, admission and
// completion. The upgrade and installed-skill arms have their own projects.
func TestPLCapstone(t *testing.T) {
	host := e2eutil.ResolveCapstoneBinary(t)
	e2eutil.AttributeBinary(t, host.Binary)
	t.Run("planning_lifecycle", func(t *testing.T) { plLifecycle(t, host.Binary) })
	t.Run("grandfathered_claim_after_upgrade", func(t *testing.T) { plUpgrade(t, host) })
	t.Run("shipped_skill_contract", func(t *testing.T) { plSkills(t, host.Binary) })
}

func plLifecycle(t *testing.T, binary string) {
	f := e2eutil.NewCLIFixture(t, binary)
	t.Logf("selected weft --version: %s", strings.TrimSpace(f.Run(t, "--version").Out))
	project, release := plCreateRelease(t, f)
	epic := e2eutil.LocalID(t, f.Object(t, "epics", "create", "--project-id", project, "--name", "Release planning"))
	journey := e2eutil.LocalID(t, f.Object(t, "journeys", "create", "--epic-id", epic, "--name", "Operator starts an approved release"))
	create := func(t *testing.T, title string, extra ...string) string {
		t.Helper()
		return e2eutil.LocalID(t, f.Object(t, append(plTaskArgs(project, release, journey, title), extra...)...))
	}
	plain := create(t, "Show planned release status")
	design := create(t, "Design the release status display", "--needs-design")
	work := create(t, "Render the running release status")
	claims := []struct{ id, before string }{
		{plain, "todo"},
		{design, "needs_design"},
	}
	t.Run("wsjf_and_plan_review_advisories", func(t *testing.T) {
		// The reviewed sequence is newest first. Create the higher score first
		// so the later-created, lower score precedes it without a dependency.
		high := create(t, "Display the release start action", plWSJFArgs(9, 8, 7, 3)...)
		low := create(t, "Show the release page footer", plWSJFArgs(2, 3, 4, 3)...)
		for i := range 15 {
			create(t, fmt.Sprintf("Show checklist step %02d", i+1))
		}
		plPlanReview(t, f, release, high, low)
	})
	t.Run("planned_release_refuses_claims", func(t *testing.T) {
		e2eutil.AssertFields(t, f.Object(t, "releases", "get", "--id", release), map[string]any{"status": "planned"})
		for _, task := range claims {
			t.Run(task.before, func(t *testing.T) {
				plTaskStatus(t, f, task.id, task.before)
				plRefused(t, f, plReleaseNotInProgress, plClaimArgs(task.id)...)
				plTaskStatus(t, f, task.id, task.before)
			})
		}
	})

	// The normal release transition runs its plan gate. This fixture supplies
	// the criteria, estimates and scope links it needs, with no force or waiver.
	f.Run(t, append(strings.Fields(plReleaseStartCommand), "--id", release)...)
	e2eutil.AssertFields(t, f.Object(t, "releases", "get", "--id", release), map[string]any{"status": plRunning})
	t.Run("running_release_admits_claims", func(t *testing.T) {
		for _, task := range claims {
			f.Run(t, plClaimArgs(task.id)...)
			plTaskStatus(t, f, task.id, "claimed")
			row := plHistoryEvent(t, f, task.id, "lifecycle_event", "claim")
			e2eutil.AssertFields(t, row, map[string]any{"old_status": task.before, "new_status": "claimed", "changed_by": plAgent})
			plReleaseCheck(t, row, release, "passed")
		}
	})
	t.Run("release_addition_requires_approval", func(t *testing.T) {
		const approver, reason = "fixture operator", "Record the receipt before rollout"
		approve := func(args []string) []string {
			return append(args, plAdditionApprovedByFlag, approver, plAdditionReasonFlag, reason)
		}
		assertAdded := func(t *testing.T, id, operation string) {
			t.Helper()
			e2eutil.AssertFields(t, f.Object(t, "tasks", "get", "--task-id", id), map[string]any{"release_id": release})
			row := plHistoryEvent(t, f, id, "event_kind", "release_addition_approved")
			e2eutil.AssertFields(t, row, map[string]any{
				"release_id": release, "operation": operation, "release_addition_approved_by": approver, "release_addition_reason": reason,
			})
		}
		t.Run("create", func(t *testing.T) {
			args := plTaskArgs(project, release, journey, "Show the operator approval receipt")
			plRefused(t, f, plAdditionRequired, args...)
			plRefused(t, f, plAdditionIncomplete, append(args, plAdditionApprovedByFlag, approver)...)
			id := e2eutil.LocalID(t, f.Object(t, approve(args)...))
			assertAdded(t, id, "create")
		})
		t.Run("move_from_backlog", func(t *testing.T) {
			id := e2eutil.LocalID(t, f.Object(t, "tasks", "create", "--project-id", project, "--journey-id", journey,
				"--name", "Show the previously backlogged detail", "--acceptance-criteria", "Verify the detail on the planning page"))
			args := []string{"tasks", "update", "--task-id", id, "--release-id", release}
			plRefused(t, f, plAdditionRequired, args...)
			f.Run(t, approve(args)...)
			assertAdded(t, id, "update")
		})
	})
	t.Run("completion_requires_checked_work", func(t *testing.T) {
		f.Run(t, plClaimArgs(work)...)
		plRefused(t, f, plReleaseCheckRequired, plCompleteArgs(work)...)
		plTaskStatus(t, f, work, "claimed")
		f.Run(t, "tasks", "update", "--task-id", work, "--agent-id", plAgent, "--status", plRunning)
		row := plHistoryEvent(t, f, work, "lifecycle_event", "release_checked_work")
		e2eutil.AssertFields(t, row, map[string]any{"old_status": "claimed", "new_status": plRunning})
		plReleaseCheck(t, row, release, "passed")
		f.Run(t, plCompleteArgs(work)...)
		plTaskStatus(t, f, work, "completed")
	})
}

func plPlanReview(t *testing.T, f e2eutil.CLIFixture, release, high, low string) {
	t.Helper()
	task := f.Object(t, "tasks", "get", "--task-id", high)
	e2eutil.AssertFields(t, task, map[string]any{
		"wsjf_user_value": 9, "wsjf_time_criticality": 8, "wsjf_risk_reduction": 7,
		"wsjf_job_size": 3, "wsjf_scored_by": plAgent, "wsjf": "8.00",
	})
	review := f.Object(t, "releases", "review", "--id", release)
	e2eutil.AssertFields(t, review, map[string]any{"passed": true, "source": "local", "plugin_source": "weft-local", "review_scope": "structural", "content_evaluated": false})
	if v, ok := review["score"]; ok {
		t.Errorf("structural plan review carries score=%v, want no score", v)
	}
	if checks, ok := review["checks_run"].([]any); !ok || len(checks) == 0 {
		t.Errorf("plan review checks_run=%v, want a non-empty array", review["checks_run"])
	}
	scores := e2eutil.RowsField(t, review, "task_scores")
	if len(scores) != 20 {
		t.Errorf("plan review reports %d task scores, want 20", len(scores))
	}
	positions := map[string]int{}
	for i, item := range scores {
		row, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("plan review task score %d has type %T, want object", i, item)
		}
		id := e2eutil.StringField(t, row, "task_id")
		positions[id] = i
		switch id {
		case high:
			e2eutil.AssertFields(t, row, map[string]any{"wsjf": "8.00", "wsjf_status": "scored"})
		case low:
			e2eutil.AssertFields(t, row, map[string]any{"wsjf": "3.00", "wsjf_status": "scored"})
		}
	}
	lowPos, lowFound := positions[low]
	highPos, highFound := positions[high]
	if !lowFound || !highFound || lowPos >= highPos {
		t.Errorf("reviewed sequence positions=%v, want low-scoring task %s before high-scoring task %s", positions, low, high)
	}
	want := map[string]string{plOversize: "release has 20 tasks. Aim for fewer than 20.",
		plWSJFOutOfOrder: fmt.Sprintf("task %s (WSJF 8.00) appears after task %s (WSJF 3.00) in the reviewed sequence", high, low)}
	seen := map[string]int{}
	var findings []map[string]any
	if review["findings"] != nil {
		findings = e2eutil.FindingRows(t, review)
	}
	for _, finding := range findings {
		category := e2eutil.StringField(t, finding, "category")
		if message, ok := want[category]; ok {
			seen[category]++
			e2eutil.AssertFields(t, finding, map[string]any{"severity": "INFO", "message": message})
			if category == plWSJFOutOfOrder {
				e2eutil.AssertFields(t, finding, map[string]any{"task_id": high})
			}
		}
	}
	for _, category := range []string{plOversize, plWSJFOutOfOrder} {
		if seen[category] != 1 {
			t.Errorf("plan review found %d %s findings, want 1 INFO finding", seen[category], category)
		}
	}
}

func plSkills(t *testing.T, binary string) {
	f := e2eutil.NewCLIFixture(t, binary)
	f.Run(t, "install", "--client", "claude-code", "--scope", "user")
	const planningDocs = "weft docs get --topic release-planning"
	for _, skill := range []struct {
		name    string
		anchors []string
	}{
		{"agent-dispatch-burndown", []string{plReleaseGetExample, plReleaseStartExample,
			"Dispatch only when its status is `" + plRunning + "`", "Claiming a `needs_design` task starts work",
			"Where the `release_in_progress` precondition refuses a claim", `tasks action=complete task_id="<task_id>"`,
			// The checked work entry the lifecycle arm requires before completion.
			`tasks action=update task_id="<task_id>" agent_id="<id>" status=` + plRunning,
			"Completing straight from `claimed` is refused with `" + plReleaseCheckRequired + "`"}},
		{"coordinator-task-discipline", []string{plReleaseGetExample, "Design-required (`needs_design`) claims are included",
			`tasks action=claim task_id="<id>"`, `tasks action=complete task_id="<id>"`, planningDocs,
			`tasks action=update task_id="<id>" agent_id="<your_id>" status=` + plRunning,
			"completing straight from `claimed` is refused with `" + plReleaseCheckRequired + "`"}},
		{"plan-breakdown", []string{plReleaseReviewExample, "Compose a new release from the top of the WSJF ranking",
			"Do not add work to an in-progress release without the operator's approval", planningDocs}},
		{"plan-review-burndown", []string{plReleaseReviewExample, "Check the release's size and WSJF order",
			"**Review budget.** Each change gets one automated weft review, plus at most one independent read.", "Do not add work to an in-progress release without the operator's approval", planningDocs}},
	} {
		body := e2eutil.ReadTestFile(t, filepath.Join(f.Root, ".claude", "skills", skill.name, "SKILL.md"))
		body = strings.Join(strings.Fields(body), " ")
		// The lifecycle arm executes the named actions and asserts the exact
		// public error kinds for the policy refusals on the selected binary.
		for _, anchor := range skill.anchors {
			if !strings.Contains(body, anchor) {
				t.Errorf("installed skill %s is missing %q", skill.name, anchor)
			}
		}
	}
	// The skills delegate the flag spelling to this served topic. The same
	// flags are exercised for both task mutations in the lifecycle arm.
	docs := f.Object(t, "docs", "get", "--topic", "release-planning", "-o", "json")
	body := e2eutil.StringField(t, docs, "content")
	for _, flag := range []string{plAdditionApprovedByFlag, plAdditionReasonFlag} {
		if !strings.Contains(body, "`"+flag+"`") {
			t.Errorf("served release-planning topic is missing %s", flag)
		}
	}
}

func plWSJFArgs(value, criticality, risk, size int) []string {
	return []string{"--wsjf-user-value", strconv.Itoa(value), "--wsjf-time-criticality", strconv.Itoa(criticality),
		"--wsjf-risk-reduction", strconv.Itoa(risk), "--wsjf-job-size", strconv.Itoa(size), "--agent-id", plAgent}
}
