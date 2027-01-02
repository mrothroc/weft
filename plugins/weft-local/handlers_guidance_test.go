package weftlocal

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/testfixture"
)

func newLiveGuidancePlugin(t *testing.T, opts ...Option) *Plugin {
	t.Helper()
	dir := t.TempDir()
	opts = append([]Option{WithProjectRoot(dir)}, opts...)
	p, err := New(initializeLazyStoreRoot(t, dir), opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { _ = p.Close() })
	return p
}

func liveCall(t *testing.T, p *Plugin, tool string, args map[string]any) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("marshal %s args: %v", tool, err)
	}
	res, err := p.HandleRequest(context.Background(), tool, raw)
	if err != nil {
		t.Fatalf("%s %v: %v", tool, args, err)
	}
	return res
}

func livePatternGuidance(t *testing.T, raw json.RawMessage) mcp.PatternGuidance {
	t.Helper()
	var env struct {
		PatternGuidance mcp.PatternGuidance `json:"pattern_guidance"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal response: %v\nraw: %s", err, raw)
	}
	return env.PatternGuidance
}

func liveID(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var env struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal id: %v\nraw: %s", err, raw)
	}
	if env.ID == "" {
		t.Fatalf("response did not contain id: %s", raw)
	}
	return env.ID
}

func liveProjectID(t *testing.T, p *Plugin) string {
	t.Helper()
	return liveID(t, liveCall(t, p, "projects", map[string]any{
		"action": "create",
		"name":   "guidance-project",
	}))
}

func liveReleaseID(t *testing.T, p *Plugin, projectID, name string) string {
	t.Helper()
	return liveID(t, liveCall(t, p, "releases", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       name,
	}))
}

func liveTaskID(t *testing.T, p *Plugin, projectID, releaseID, title string, needsDesign bool) string {
	t.Helper()
	args := map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       title,
	}
	if releaseID != "" {
		args["release_id"] = releaseID
	}
	if needsDesign {
		args["needs_design"] = true
	}
	return liveID(t, liveCall(t, p, "tasks", args))
}

func requireGuidanceContains(t *testing.T, raw json.RawMessage, want ...string) mcp.PatternGuidance {
	t.Helper()
	g := livePatternGuidance(t, raw)
	if g.Guidance == "" {
		t.Fatalf("expected pattern_guidance, got none; raw: %s", raw)
	}
	for _, s := range want {
		if !strings.Contains(g.Guidance, s) {
			t.Fatalf("guidance missing %q\nactual: %s\nraw: %s", s, g.Guidance, raw)
		}
	}
	return g
}

func requireGuidanceAction(t *testing.T, g mcp.PatternGuidance, want string) {
	t.Helper()
	for _, a := range g.RequiredActions {
		if strings.Contains(a.Command, want) {
			return
		}
	}
	t.Fatalf("required_actions missing command containing %q: %#v", want, g.RequiredActions)
}

func requireNoGuidanceAction(t *testing.T, g mcp.PatternGuidance, forbidden ...string) {
	t.Helper()
	for _, a := range g.RequiredActions {
		for _, f := range forbidden {
			if strings.Contains(a.Command, f) {
				t.Fatalf("required_actions must not contain command containing %q: %#v", f, g.RequiredActions)
			}
		}
	}
}

func requireNoGuidance(t *testing.T, raw json.RawMessage, forbidden ...string) {
	t.Helper()
	g := livePatternGuidance(t, raw)
	if g.Guidance == "" {
		return
	}
	for _, s := range forbidden {
		if strings.Contains(g.Guidance, s) {
			t.Fatalf("unexpected guidance containing %q: %s\nraw: %s", s, g.Guidance, raw)
		}
	}
	if len(forbidden) == 0 {
		t.Fatalf("unexpected pattern_guidance: %s\nraw: %s", g.Guidance, raw)
	}
}

func TestLiveGuidance_CreateResponses(t *testing.T) {
	p := newLiveGuidancePlugin(t)

	projectRaw := liveCall(t, p, "projects", map[string]any{
		"action": "create",
		"name":   "Project Guidance",
	})
	projectID := liveID(t, projectRaw)
	projectGuidance := requireGuidanceContains(t, projectRaw, "Project 'Project Guidance' created")
	// A new project is not a required next step: the single required action is a
	// project-only task create (epic/release planning is optional guidance text).
	if projectGuidance.NextStepRequired {
		t.Errorf("project create guidance must not require a next step, got: %#v", projectGuidance)
	}
	if len(projectGuidance.RequiredActions) != 1 {
		t.Errorf("project create guidance must have exactly one required action, got %d: %#v", len(projectGuidance.RequiredActions), projectGuidance.RequiredActions)
	}
	requireGuidanceAction(t, projectGuidance, "tasks action=create project_id="+projectID)
	requireNoGuidanceAction(t, projectGuidance, "epics action=", "releases action=")

	epicRaw := liveCall(t, p, "epics", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "Epic Guidance",
	})
	epicID := liveID(t, epicRaw)
	epicGuidance := requireGuidanceContains(t, epicRaw, "Epic 'Epic Guidance' created")
	requireGuidanceAction(t, epicGuidance, "journeys action=create epic_id="+epicID)

	journeyRaw := liveCall(t, p, "journeys", map[string]any{
		"action":  "create",
		"epic_id": epicID,
		"name":    "Journey Guidance",
	})
	journeyID := liveID(t, journeyRaw)
	journeyGuidance := requireGuidanceContains(t, journeyRaw, "Journey 'Journey Guidance' created")
	requireGuidanceAction(t, journeyGuidance, "tasks action=create journey_id="+journeyID)

	taskRaw := liveCall(t, p, "tasks", map[string]any{
		"action":     "create",
		"project_id": projectID,
		"name":       "Implementation Task",
	})
	taskID := liveID(t, taskRaw)
	taskGuidance := requireGuidanceContains(t, taskRaw, "Task 'Implementation Task' created", "ready to be claimed")
	requireGuidanceAction(t, taskGuidance, "tasks action=claim task_id="+taskID)

	designTaskRaw := liveCall(t, p, "tasks", map[string]any{
		"action":       "create",
		"project_id":   projectID,
		"name":         "Design Task",
		"needs_design": true,
	})
	designTaskID := liveID(t, designTaskRaw)
	designTaskGuidance := requireGuidanceContains(t, designTaskRaw, "Task 'Design Task' created", "requires technical design")
	requireGuidanceAction(t, designTaskGuidance, "designs action=store task_id="+designTaskID)

	for _, action := range []string{"create", "store"} {
		taskForDesign := liveTaskID(t, p, projectID, "", "Design "+action, true)
		raw := liveCall(t, p, "designs", testfixture.DesignInput(map[string]any{"action": action, "task_id": taskForDesign, "agent_id": "guidance-author"}, "<problem_analysis>p</problem_analysis><proposed_solution>s</proposed_solution><implementation_plan>i</implementation_plan><technical_decisions>t</technical_decisions><testing_strategy>test</testing_strategy><risk_assessment>risk</risk_assessment>"))
		g := requireGuidanceContains(t, raw, "Design stored")
		requireGuidanceAction(t, g, "designs action=review task_id="+taskForDesign)
	}
}

func TestLiveGuidance_TaskLifecycleResponses(t *testing.T) {
	p := newLiveGuidancePlugin(t)
	projectID := liveProjectID(t, p)
	taskID := liveTaskID(t, p, projectID, "", "Lifecycle Task", false)

	claimRaw := liveCall(t, p, "tasks", map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "agent-a",
	})
	claimGuidance := requireGuidanceContains(t, claimRaw, "Task 'Lifecycle Task' claimed", "claim expires")
	requireGuidanceAction(t, claimGuidance, "tasks action=update task_id="+taskID+" status=in_progress")
	requireGuidanceAction(t, claimGuidance, "tasks action=log_progress task_id="+taskID+" agent_id=agent-a percentage=0")

	liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": taskID, "status": "in_progress"})
	liveCall(t, p, "tasks", map[string]any{
		"action": "log_progress", "task_id": taskID, "agent_id": "agent-a",
		"percentage": 0, "notes": "Check the task against its acceptance criteria.",
	})

	progressRaw := liveCall(t, p, "tasks", map[string]any{
		"action":     "log_progress",
		"task_id":    taskID,
		"agent_id":   "agent-a",
		"percentage": 50,
		"notes":      "halfway",
	})
	progressGuidance := requireGuidanceContains(t, progressRaw, "Progress logged for task 'Lifecycle Task': 50%")
	requireGuidanceAction(t, progressGuidance, "tasks action=log_progress task_id="+taskID)

	progress100Raw := liveCall(t, p, "tasks", map[string]any{
		"action":     "log_progress",
		"task_id":    taskID,
		"agent_id":   "agent-a",
		"percentage": 100,
		"notes":      "ready",
	})
	progress100Guidance := requireGuidanceContains(t, progress100Raw, "Progress logged for task 'Lifecycle Task': 100%")
	if progress100Guidance.TotalSteps != 1 {
		t.Fatalf("100%% progress TotalSteps = %d, want 1", progress100Guidance.TotalSteps)
	}

	completeRaw := liveCall(t, p, "tasks", map[string]any{
		"action":   "complete",
		"task_id":  taskID,
		"agent_id": "agent-a",
		"summary":  "done",
	})
	completeGuidance := requireGuidanceContains(t, completeRaw, "Task 'Lifecycle Task' completed: done")
	requireGuidanceAction(t, completeGuidance, "tasks action=list project_id="+projectID+" status=todo")
	requireGuidanceAction(t, completeGuidance, "tasks action=claim task_id=<task_id> agent_id=agent-a")
	if completeGuidance.NextStepRequired {
		t.Fatalf("completion guidance NextStepRequired = true, want false")
	}
	if completeGuidance.SuggestedCommitMessage == "" {
		t.Fatal("completion guidance should include suggested commit message")
	}

	releasableID := liveTaskID(t, p, projectID, "", "Release Lifecycle Task", false)
	liveCall(t, p, "tasks", map[string]any{
		"action":   "claim",
		"task_id":  releasableID,
		"agent_id": "agent-a",
	})
	releaseRaw := liveCall(t, p, "tasks", map[string]any{
		"action":   "release",
		"task_id":  releasableID,
		"agent_id": "agent-a",
		"reason":   "blocked",
	})
	releaseGuidance := requireGuidanceContains(t, releaseRaw, "Task 'Release Lifecycle Task' released: blocked")
	requireGuidanceAction(t, releaseGuidance, "tasks action=claim task_id="+releasableID+" agent_id=<agent_id>")
	if releaseGuidance.NextStepRequired {
		t.Fatalf("release guidance NextStepRequired = true, want false")
	}
}

func TestLiveGuidance_TaskClaimNeedsDesignAcceptedForDesignWork(t *testing.T) {
	// Claiming a needs_design task is ACCEPTED: the software-engineering process
	// declares that state `claimable: true` with `executor_action: design`, so
	// the claim is how an executor is handed the DESIGN stage. The approved
	// design is the deliverable of that stage, and the workflow binds
	// `approved_design_if_required` to the claimed->in_progress edge instead
	// (proved by pluginserver's
	// TestSchedulerEvaluateTransition_ClaimedToInProgress_RequiresApprovedDesign).
	//
	// This test previously asserted the claim was REJECTED, which is the defect
	// it now guards: enforcing the design requirement at claim time made every
	// design-gated task undispatchable, because the executor could never be
	// given the job of writing the design.
	//
	// Asserting the returned guidance (not just the absence of an error) is
	// deliberate — a claim that succeeded but told the agent to start coding
	// would be just as broken as the old refusal.
	p := newLiveGuidancePlugin(t)
	projectID := liveProjectID(t, p)
	taskID := liveTaskID(t, p, projectID, "", "Needs Design Task", true)

	raw, err := json.Marshal(map[string]any{
		"action":   "claim",
		"task_id":  taskID,
		"agent_id": "designer",
	})
	if err != nil {
		t.Fatalf("marshal claim args: %v", err)
	}
	res, err := p.HandleRequest(context.Background(), "tasks", raw)
	if err != nil {
		t.Fatalf("claim of a needs_design task was rejected (%v); the design stage is claimable "+
			"in the process definition and must be claimable for design work", err)
	}

	var claimed struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(res, &claimed); err != nil {
		t.Fatalf("unmarshal claim response: %v\nraw: %s", err, res)
	}
	if claimed.Status != string(model.TaskStatusClaimed) {
		t.Fatalf("status after claim = %q, want %q", claimed.Status, model.TaskStatusClaimed)
	}
	requireGuidanceContains(t, res, "design", "Do NOT write code until the design is approved")
}

func liveApprovedReleaseTask(t *testing.T, p *Plugin, projectID, releaseID, title string) string {
	t.Helper()
	return liveID(t, liveCall(t, p, "tasks", map[string]any{
		"action": "create", "project_id": projectID, "release_id": releaseID, "name": title,
		"release_addition_approved_by": "fixture operator", "release_addition_reason": "exercise release guidance",
	}))
}

func TestLiveGuidance_TasksListReleaseHints(t *testing.T) {
	t.Run("ready for review when all tasks complete", func(t *testing.T) {
		p := newLiveGuidancePlugin(t)
		projectID := liveProjectID(t, p)
		releaseID := liveReleaseID(t, p, projectID, "ready-release")
		liveCall(t, p, "releases", map[string]any{
			"action": "update",
			"id":     releaseID,
			"status": "in_progress",
		})
		for _, title := range []string{"done-a", "done-b"} {
			taskID := liveApprovedReleaseTask(t, p, projectID, releaseID, title)
			liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": taskID, "agent_id": "agent-a"})
			liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": taskID, "status": "in_progress"})
			liveCall(t, p, "tasks", map[string]any{"action": "complete", "task_id": taskID, "agent_id": "agent-a", "summary": "done"})
		}

		raw := liveCall(t, p, "tasks", map[string]any{
			"action":     "list",
			"project_id": projectID,
			"release_id": releaseID,
		})
		g := requireGuidanceContains(t, raw, "All tasks in release 'ready-release' are completed", "code review")
		requireGuidanceAction(t, g, `code action=review project_id="<project_id>" release_id=`+releaseID)
	})

	t.Run("planned release with active work", func(t *testing.T) {
		p := newLiveGuidancePlugin(t)
		projectID := liveProjectID(t, p)
		releaseID := liveReleaseID(t, p, projectID, "planned-active")
		taskID := liveTaskID(t, p, projectID, releaseID, "started", false)
		liveCall(t, p, "tasks", map[string]any{
			"action": "claim", "task_id": taskID, "agent_id": "agent-a",
			"claim_waiver_approved_by": "operator", "claim_waiver_reason": "exercise active work hint",
		})

		raw := liveCall(t, p, "tasks", map[string]any{
			"action":     "list",
			"project_id": projectID,
			"release_id": releaseID,
		})
		g := requireGuidanceContains(t, raw, "Release 'planned-active' is still 'planned'", "Transition it to in_progress")
		requireGuidanceAction(t, g, "releases action=update id="+releaseID+" status=in_progress")
	})

	t.Run("no hint when tasks incomplete", func(t *testing.T) {
		p := newLiveGuidancePlugin(t)
		projectID := liveProjectID(t, p)
		releaseID := liveReleaseID(t, p, projectID, "incomplete-release")
		liveCall(t, p, "releases", map[string]any{
			"action": "update",
			"id":     releaseID,
			"status": "in_progress",
		})
		doneID := liveApprovedReleaseTask(t, p, projectID, releaseID, "done")
		liveApprovedReleaseTask(t, p, projectID, releaseID, "todo")
		liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": doneID, "agent_id": "agent-a"})
		liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": doneID, "status": "in_progress"})
		liveCall(t, p, "tasks", map[string]any{"action": "complete", "task_id": doneID, "agent_id": "agent-a", "summary": "done"})

		raw := liveCall(t, p, "tasks", map[string]any{
			"action":     "list",
			"project_id": projectID,
			"release_id": releaseID,
		})
		requireNoGuidance(t, raw)
	})

	t.Run("no false review ready hint when paginated", func(t *testing.T) {
		p := newLiveGuidancePlugin(t)
		projectID := liveProjectID(t, p)
		releaseID := liveReleaseID(t, p, projectID, "paginated-release")
		liveCall(t, p, "releases", map[string]any{
			"action": "update",
			"id":     releaseID,
			"status": "in_progress",
		})
		for _, title := range []string{"done-a", "done-b"} {
			taskID := liveApprovedReleaseTask(t, p, projectID, releaseID, title)
			liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": taskID, "agent_id": "agent-a"})
			liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": taskID, "status": "in_progress"})
			liveCall(t, p, "tasks", map[string]any{"action": "complete", "task_id": taskID, "agent_id": "agent-a", "summary": "done"})
		}

		raw := liveCall(t, p, "tasks", map[string]any{
			"action":     "list",
			"project_id": projectID,
			"release_id": releaseID,
			"limit":      1,
		})
		requireNoGuidance(t, raw, "All tasks in release")
	})
}

func TestLiveGuidance_TasksListReviewReadyWinsOverWorkerHint(t *testing.T) {
	p := newLiveGuidancePlugin(t)
	projectID := liveProjectID(t, p)
	releaseID := liveReleaseID(t, p, projectID, "review-wins")
	liveCall(t, p, "releases", map[string]any{
		"action": "update",
		"id":     releaseID,
		"status": "in_progress",
	})
	taskID := liveApprovedReleaseTask(t, p, projectID, releaseID, "done")
	liveCall(t, p, "tasks", map[string]any{"action": "claim", "task_id": taskID, "agent_id": "agent-a"})
	liveCall(t, p, "tasks", map[string]any{"action": "update", "task_id": taskID, "status": "in_progress"})
	liveCall(t, p, "tasks", map[string]any{"action": "complete", "task_id": taskID, "agent_id": "agent-a", "summary": "done"})

	lanes := liveLaneSnapshot(t, "codex")
	raw := liveCall(t, p, "tasks", map[string]any{
		"action":        "list",
		"project_id":    projectID,
		"release_id":    releaseID,
		"_worker_lanes": lanes,
	})
	g := requireGuidanceContains(t, raw, "All tasks in release 'review-wins' are completed")
	if strings.Contains(g.Guidance, "Local engines") {
		t.Fatalf("review-ready guidance should win over worker hint, got: %s", g.Guidance)
	}
}

func TestLiveGuidance_ReleasesListUnreviewedDeployedHint(t *testing.T) {
	p := newLiveGuidancePlugin(t)
	ctx := context.Background()
	projectID := liveProjectID(t, p)
	if _, err := p.services.entity.Releases.Create(ctx, model.CreateRelease{
		ProjectID: projectID,
		Name:      "deployed-unreviewed",
		Status:    string(model.ReleaseStatusDeployed),
	}); err != nil {
		t.Fatalf("fixture deployed release: %v", err)
	}
	if _, err := p.services.entity.Releases.Create(ctx, model.CreateRelease{
		ProjectID: projectID,
		Name:      "planned",
	}); err != nil {
		t.Fatalf("fixture planned release: %v", err)
	}

	raw := liveCall(t, p, "releases", map[string]any{
		"action":     "list",
		"project_id": projectID,
	})
	g := requireGuidanceContains(t, raw, "deployed release(s) have not been code reviewed", "deployed-unreviewed")
	requireGuidanceAction(t, g, "releases action=review")
}
