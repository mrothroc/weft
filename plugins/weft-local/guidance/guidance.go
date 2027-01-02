// Package guidance owns the SDLC workflow guidance text emitted in weft-local
// tool responses. It builds neutral mcp.PatternGuidance values from the plugin's
// own SDLC vocabulary (tasks, designs, releases, epics, journeys, projects and
// their statuses). The host (internal/mcp) provides only the neutral guidance
// primitives — types, the Step helper, and GuidedResult — and names no SDLC
// entity or status. All SDLC-specific next-step content lives here.
package guidance

import (
	"fmt"
	"log/slog"
	"strings"

	"wefthq.dev/weft/internal/mcp"
)

// ReleaseRef is a neutral identifier+name pair for a release, used by guidance
// builders that operate over a set of releases.
type ReleaseRef struct {
	ID   string
	Name string
}

// --- Action formatting helpers ---
// Centralize SDLC tool command syntax so changes propagate automatically.

func taskCmd(action string, params ...string) string { return mcp.ToolCmd("tasks", action, params...) }
func designCmd(action string, params ...string) string {
	return mcp.ToolCmd("designs", action, params...)
}
func designStoreCmd(params ...string) string { return mcp.ToolCmd("designs", "store", params...) }
func releaseCmd(action string, params ...string) string {
	return mcp.ToolCmd("releases", action, params...)
}
func epicCmd(action string, params ...string) string { return mcp.ToolCmd("epics", action, params...) }
func journeyCmd(action string, params ...string) string {
	return mcp.ToolCmd("journeys", action, params...)
}
func codeCmd(action string, params ...string) string { return mcp.ToolCmd("code", action, params...) }

// --- Task guidance ---

// ClaimGuidance creates pattern guidance after a task is claimed.
func ClaimGuidance(taskID, taskName, agentID string) mcp.PatternGuidance {
	actions := []mcp.ActionStep{
		mcp.Step(taskCmd("update", "task_id="+taskID, "status=in_progress"), "Move the task to in_progress before completion"),
		mcp.Step(taskCmd("log_progress", "task_id="+taskID, "agent_id="+agentID, "percentage=0", "notes=\"<describe your approach>\""), "Log initial progress immediately to prevent claim timeout"),
		mcp.Step(taskCmd("log_progress", "task_id="+taskID, "agent_id="+agentID, "percentage=<progress>"), "Continue logging progress as work advances"),
	}
	return mcp.PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance: fmt.Sprintf(
			"Task '%s' claimed. Move it to in_progress, then immediately log your approach at 0%% — "+
				"your claim expires if no progress is logged within 30 minutes. "+
				"Continue logging progress as work advances."+claimOwnership,
			taskName),
	}
}

// claimOwnership states who owns completion after a claim, per assignment
// shape. A solo agent (the first-use path) completes its own task once the
// acceptance criteria pass. For delegated work, claiming does not authorise the
// claimant to complete: it reports readiness and evidence, and the coordinator
// verifies and completes. Managed agents hand their stage result to the worker.
const claimOwnership = " For solo work, you complete the task yourself after its acceptance criteria pass, following agent-onboarding's solo completion procedure. For delegated work, completion is not the claimant's to take: report readiness and evidence to the coordinator, who verifies and completes the task. Managed agents return their stage result to the worker."

// RevisionGuidance creates pattern guidance when claiming a needs_design task.
func RevisionGuidance(taskID, taskName string) mcp.PatternGuidance {
	actions := []mcp.ActionStep{
		mcp.Step(designCmd("get_by_task", "task_id="+taskID), "Retrieve existing design and review feedback"),
		mcp.Step("", "Revise the design based on review feedback"),
		mcp.Step(designStoreCmd("task_id="+taskID, "content=<revised_design>"), "Store the revised design"),
		mcp.Step(designCmd("review", "task_id="+taskID), "Re-run the structural review on the revised design"),
		mcp.Step(designCmd("attest", fmt.Sprintf(designAttestStepFormat, taskID, "<structural_review_id>")), "Obtain a new independent attestation from a reviewer that is not the design's author or the task's claimant"),
	}
	return mcp.PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance: fmt.Sprintf(
			"Task '%s' requires design approval before implementation. "+
				"Retrieve the existing design and review feedback first: %s. "+
				"Revise to address feedback, re-store, then re-run the structural review and obtain a new independent attestation. The structural review does not approve, so a stale attestation cannot carry the revision. Do NOT write code until the design is approved."+claimOwnership,
			taskName, designCmd("get_by_task", "task_id="+taskID)),
	}
}

// ReleaseTaskGuidance creates pattern guidance after a task claim is released.
func ReleaseTaskGuidance(taskID, taskName, reason string) mcp.PatternGuidance {
	actions := []mcp.ActionStep{
		mcp.Step(taskCmd("claim", "task_id="+taskID, "agent_id=<agent_id>"), "Re-claim this task using your agent ID"),
	}
	return mcp.PatternGuidance{
		NextStepRequired: false,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance:         fmt.Sprintf("Task '%s' released: %s. The task is now available for any agent to claim.", taskName, reason),
	}
}

// ProgressGuidance creates pattern guidance after progress is logged.
func ProgressGuidance(taskID, taskName string, percentage int, agentID string) mcp.PatternGuidance {
	ownership := " Progress does not advance lifecycle. For delegated work, report readiness and evidence to the coordinator, who verifies and completes the task. Managed agents return their stage result to the worker. For solo work, follow agent-onboarding's solo completion procedure."
	if percentage >= 100 {
		actions := []mcp.ActionStep{
			mcp.Step("", "Report readiness and acceptance evidence through your assignment's handoff procedure."),
		}
		return mcp.PatternGuidance{
			NextStepRequired: true,
			StepNumber:       1,
			TotalSteps:       len(actions),
			RequiredActions:  actions,
			Guidance:         fmt.Sprintf("Progress logged for task '%s': 100%%. Report readiness with evidence when the assigned stage is finished; 100%% progress does not establish design approval or task completion.", taskName) + ownership,
		}
	}
	actions := []mcp.ActionStep{
		mcp.Step(taskCmd("log_progress", "task_id="+taskID, "agent_id="+agentID, "percentage=<progress>"), "Continue logging progress"),
	}
	return mcp.PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance:         fmt.Sprintf("Progress logged for task '%s': %d%%. Continue working and log progress as work advances.", taskName, percentage) + ownership,
	}
}

// CompletionGuidance creates pattern guidance after a task is completed.
func CompletionGuidance(projectID, taskName, summary, agentID string) mcp.PatternGuidance {
	// A first task can finish before the user has bound a workspace. Never
	// broaden a follow-up read to other projects if the task has no project.
	var actions []mcp.ActionStep
	if strings.TrimSpace(projectID) != "" {
		actions = []mcp.ActionStep{
			mcp.Step(taskCmd("list", "project_id="+projectID, "status=todo"), "Find an available task in this project and use its ID in the claim command"),
			mcp.Step(taskCmd("claim", "task_id=<task_id>", "agent_id="+agentID), "Claim the selected task"),
		}
	}
	return mcp.PatternGuidance{
		NextStepRequired:       false,
		StepNumber:             1,
		TotalSteps:             len(actions),
		RequiredActions:        actions,
		Guidance:               fmt.Sprintf("Task '%s' completed: %s Agent '%s' is now available for new work.", taskName, asSentence(summary), agentID),
		SuggestedCommitMessage: fmt.Sprintf("feat: complete task '%s'", taskName),
	}
}

// asSentence trims trailing whitespace from free text supplied by the caller and
// ends it with a period unless it already ends a sentence, so composed guidance
// never prints a doubled period.
func asSentence(text string) string {
	text = strings.TrimRight(text, " \t\r\n")
	if strings.HasSuffix(text, ".") || strings.HasSuffix(text, "!") || strings.HasSuffix(text, "?") {
		return text
	}
	return text + "."
}

// --- Project/Epic/Journey/Task creation guidance ---

// ProjectCreateGuidance creates pattern guidance after a project is created.
// A brand-new project does not require release or epic planning: the smallest
// useful next step is a single project-only task with acceptance criteria (it
// resolves to the project's Backlog journey automatically). Release and epic
// planning remain discoverable as optional steps for larger bodies of work.
func ProjectCreateGuidance(projectID, projectName string) mcp.PatternGuidance {
	actions := []mcp.ActionStep{
		mcp.Step(
			taskCmd("create", "project_id="+projectID, `name="Task Title"`, `description="..."`, `acceptance_criteria="..."`),
			"Create a project-only task with acceptance criteria (uses the project's Backlog journey; no release or epic needed)",
		),
	}
	return mcp.PatternGuidance{
		NextStepRequired: false,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance: fmt.Sprintf(
			"Project '%s' created. Next: create a small project-only task with acceptance criteria; "+
				"it uses the project's Backlog journey and needs no release or epic. "+
				"Optional, for larger work: create epics to organize major work streams (%s) "+
				"and a release to track deliverables (%s).",
			projectName,
			epicCmd("create", "project_id="+projectID, `name="Epic Name"`, `description="..."`),
			releaseCmd("create", "project_id="+projectID, `name="v0.1.0"`, `description="..."`),
		),
	}
}

// EpicCreateGuidance creates pattern guidance after an epic is created.
func EpicCreateGuidance(epicID, epicName string) mcp.PatternGuidance {
	actions := []mcp.ActionStep{
		mcp.Step(journeyCmd("create", "epic_id="+epicID, "name=\"Journey Name\"", "description=\"...\""), "Create user journeys for specific workflows"),
		mcp.Step("", "Break down this epic into user journeys representing specific workflows"),
	}
	return mcp.PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance:         fmt.Sprintf("Epic '%s' created. Next: create user journeys to represent specific workflows or features within this epic.", epicName),
	}
}

// JourneyCreateGuidance creates pattern guidance after a journey is created.
func JourneyCreateGuidance(journeyID, journeyName string) mcp.PatternGuidance {
	actions := []mcp.ActionStep{
		mcp.Step(taskCmd("create", "journey_id="+journeyID, "name=\"Task Title\"", "description=\"...\"", "acceptance_criteria=\"...\""), "Create tasks that implement this journey"),
		mcp.Step("", "Break down this journey into specific, actionable tasks with acceptance criteria"),
	}
	return mcp.PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance:         fmt.Sprintf("Journey '%s' created. Next: create concrete tasks that implement this journey's functionality.", journeyName),
	}
}

// TaskCreateGuidance creates pattern guidance after a task is created.
// needsDesign indicates whether the task entered a design-required state.
func TaskCreateGuidance(taskID, taskName string, needsDesign bool) mcp.PatternGuidance {
	guidance := fmt.Sprintf("Task '%s' created.", taskName)
	var actions []mcp.ActionStep

	if needsDesign {
		guidance += " This task requires technical design before implementation."
		actions = []mcp.ActionStep{
			mcp.Step(taskCmd("claim", "task_id="+taskID, "agent_id=<agent_id>"), "Claim the task"),
			mcp.Step(designStoreCmd("task_id="+taskID, "content=<design_document>"), "Store a design document"),
			mcp.Step(designCmd("review", "task_id="+taskID), "Run the structural design check"),
		}
	} else {
		guidance += " Task is ready to be claimed and worked on."
		actions = []mcp.ActionStep{
			mcp.Step(taskCmd("claim", "task_id="+taskID, "agent_id=<agent_id>"), "Claim the task"),
			mcp.Step("", "Implement the task and log progress"),
		}
	}

	return mcp.PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance:         guidance,
	}
}

// DesignReviewIndependence states who supplies the judged design review on
// weft-local. The bundled designs review is a STRUCTURAL check: it reports
// status_transition null and never approves. The verdict belongs to a reviewer
// that is neither the design's author nor the task's current claimant, and is
// recorded with designs attest against the structural_review_id the review
// returned.
const DesignReviewIndependence = " weft-local's designs review is a structural check: it reports status_transition null and never approves. The verdict is yours to obtain, not the review's — spawn an independent reviewer agent that is neither the design's author nor the task's current claimant, or ask the human, and record it using the attestation step and the structural_review_id the review returned."

// designAttestStepFormat is the placeholder shape of a designs attest command.
// The verdict and reviewer kind stay placeholders: pre-filling verdict=APPROVED
// would nudge the caller to rubber-stamp a design nobody judged.
const designAttestStepFormat = "task_id=%s structural_review_id=%s reviewer_id=<independent_reviewer_id> reviewer_kind=<agent|human> verdict=<APPROVED|NEEDS_REVISION>"

// DesignReviewGuidance creates pattern guidance after a structural design
// review. The review itself never approves, so its result must send the caller
// to the judged verdict: an independent reviewer (neither the design's author
// nor the task's claimant) or the human, recorded with designs attest against
// the structural_review_id the review just returned.
func DesignReviewGuidance(taskID, structuralReviewID string) mcp.PatternGuidance {
	actions := []mcp.ActionStep{
		mcp.Step(designCmd("attest", fmt.Sprintf(designAttestStepFormat, taskID, structuralReviewID)), "Record the judged review from a reviewer that is not the design's author or the task's claimant"),
	}
	return mcp.PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance:         "Structural review recorded; it never approves. Record an independent reviewer's verdict with designs attest before implementation proceeds." + DesignReviewIndependence,
	}
}

// DesignCreateGuidance creates pattern guidance after a design is stored.
func DesignCreateGuidance(taskID string) mcp.PatternGuidance {
	actions := []mcp.ActionStep{
		mcp.Step(designCmd("review", "task_id="+taskID), "Run the structural review and read the structural_review_id it returns (it never approves)"),
		mcp.Step(designCmd("attest", fmt.Sprintf(designAttestStepFormat, taskID, "<structural_review_id>")), "Record the judged review from a reviewer that is not the design's author or the task's claimant"),
		mcp.Step(designCmd("get_by_task", "task_id="+taskID), "Retrieve the stored design if you need to revise it"),
	}
	return mcp.PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance:         "Design stored. Run the structural review, then record an independent reviewer's verdict with designs attest before implementation proceeds." + DesignReviewIndependence,
	}
}

// --- Release creation guidance ---

// ReleaseCreateGuidance creates pattern guidance after a release is created.
// For non-archived releases, it adds a train hint when the label is absent.
//
// workerLanes is an optional, host-sourced execution-lane snapshot. When
// present and non-empty, the in_progress branch explains the visible local,
// remote, and cloud lanes (see ReleaseStatusGuidance).
func ReleaseCreateGuidance(releaseID, releaseName, status string, labels []string, workerLanes ...mcp.WorkerLaneSnapshot) mcp.PatternGuidance {
	base := ReleaseStatusGuidance(releaseID, releaseName, status, workerLanes...)
	if status == "archived" {
		return base
	}

	// Check if any label has the "train:" namespace.
	hasTrain := false
	for _, l := range labels {
		if strings.HasPrefix(l, "train:") {
			hasTrain = true
			break
		}
	}

	if !hasTrain {
		base.Guidance += fmt.Sprintf(
			"\n\nNote: This release has no train: label. If it extends prior work, "+
				"check existing trains first (releases action=list project_id=\"<project_id>\" label=\"train:<name>\") "+
				"and add it to the same train: releases action=update id=%s "+
				`labels="train:<name>,phase:<N>"`, releaseID)
	}

	// Hint to read the planning workflow doc for structuring work.
	base.Guidance += "\n\nFor the full planning process (tasks, acceptance criteria, dependencies, KB decisions), read: docs action=get topic=\"planning-workflow\""

	return base
}

// --- Release guidance ---

// ReleaseReadyForReviewGuidance creates pattern guidance when all tasks in a
// release are completed but no code review has been run yet.
func ReleaseReadyForReviewGuidance(releaseID, releaseName string) mcp.PatternGuidance {
	cmd := codeCmd("review",
		`project_id="<project_id>"`,
		"release_id="+releaseID,
		`root="<absolute deploy checkout>"`,
		`code_files="<release files>"`,
		`guidance="<what shipped>"`,
	)
	actions := []mcp.ActionStep{
		mcp.Step(cmd, "Run the release-scoped code review (commit-bound evidence the deploy gate reads)"),
	}
	return mcp.PatternGuidance{
		NextStepRequired: false,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance: fmt.Sprintf(
			"All tasks in release '%s' are completed and no code review has been run yet. "+
				"You MUST run the automated release-scoped code review now (do NOT review manually): %s",
			releaseName, cmd),
	}
}

// UnreviewedDeployedReleaseHint builds guidance prompting a code review for
// releases that are deployed but never reviewed. The caller owns the "deployed
// and unreviewed" predicate and passes only the matching releases.
func UnreviewedDeployedReleaseHint(unreviewed []ReleaseRef) (mcp.PatternGuidance, bool) {
	if len(unreviewed) == 0 {
		return mcp.PatternGuidance{}, false
	}

	var actions []mcp.ActionStep
	for _, r := range unreviewed {
		cmd := releaseCmd("review", "id="+r.ID)
		actions = append(actions, mcp.Step(cmd, fmt.Sprintf("Run code review for release '%s'", r.Name)))
	}

	names := make([]string, len(unreviewed))
	for i, r := range unreviewed {
		names[i] = fmt.Sprintf("'%s'", r.Name)
	}

	guidance := fmt.Sprintf(
		"%d deployed release(s) have not been code reviewed: %s. "+
			"Consider running a code review to verify quality before finalizing.",
		len(unreviewed), strings.Join(names, ", "))

	return mcp.PatternGuidance{
		NextStepRequired: false,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance:         guidance,
	}, true
}

// ReleaseStatusGuidance creates pattern guidance based on release status.
//
// workerLanes is an optional, host-sourced execution-lane capability snapshot.
// When present and non-empty, the in_progress branch appends a summary of the
// visible local engines / remote workers / push-based remote dispatch lanes plus usage
// guidance, and injects a daemon enqueue step when an async lane (remote or
// cloud) is available. The host owns the live worker-listing path and pushes
// the neutral snapshot in; the SDLC-conditional rendering lives here.
func ReleaseStatusGuidance(releaseID, releaseName, status string, workerLanes ...mcp.WorkerLaneSnapshot) mcp.PatternGuidance {
	const knowledgeSearch = `knowledge action=search project_id="<project_id>" query="<ambiguity>"`
	const knowledgeDecide = `knowledge action=decide project_id="<project_id>" title="<decision_title>" rationale="<rationale>" decided_by=human`
	switch status {
	case "planned":
		review := releaseCmd("review", "id="+releaseID)
		actions := []mcp.ActionStep{
			mcp.Step("", "Create and assign tasks to this release"),
			mcp.Step(review, "Run plan review — fix blockers and record a disposition for every other finding; stop at the review budget"),
			mcp.Step(knowledgeSearch, "If a finding needs human input, check KB first, then present 3 options"),
			mcp.Step(releaseCmd("update", "id="+releaseID, "status=in_progress"), "Transition to in_progress when plan review passes"),
		}
		return mcp.PatternGuidance{
			NextStepRequired: true,
			StepNumber:       1,
			TotalSteps:       len(actions),
			RequiredActions:  actions,
			Guidance: fmt.Sprintf("Release '%s' is in planning. Assign tasks, then run plan review (%s). "+
				"One automated review plus at most one independent read: fix blockers — CRITICAL findings, or HIGH security, isolation, or data-loss findings on the user's path — and record a disposition for every other finding (fixed, refuted with evidence, or deferred to a backlog task with a named test). "+
				"Do not run review rounds past the review budget; if a blocker remains, stop and bring a scope decision (cut, fail closed, defer or split) to the operator. "+
				"If anything needs human input, first search the knowledge base. "+
				"If no prior guidance exists, present the human with 3 options, then record their decision "+
				"(%s). Only transition to in_progress after the plan review passes.", releaseName, review, knowledgeDecide),
		}
	case "in_progress":
		actions := []mcp.ActionStep{
			mcp.Step(`docs action=get topic="agent-supervision"`, "Read the agent supervision guide for spawning and monitoring"),
			mcp.Step(fmt.Sprintf(`tasks action=list project_id="<project_id>" release_id=%s`, releaseID), "List tasks to identify what can run in parallel"),
			mcp.Step("", "Use local execution for quick tasks, remote workers for parallel burndown, and push-based remote dispatch for burst capacity when available"),
			mcp.Step(releaseCmd("update", "id="+releaseID, "status=deployed"), "Mark release as deployed when all tasks complete"),
		}
		guidance := fmt.Sprintf("Release '%s' is in progress. Read the agent-supervision docs, list the tasks, identify dependency chains for parallelization, then spawn agents to burn down the work.", releaseName)
		if lanes := firstWorkerLaneSnapshot(workerLanes); !lanes.Empty() {
			if lanes.RemoteOnline > 0 || lanes.CloudDispatch {
				// Inject an enqueue step after the supervision + list steps so the
				// async lane is surfaced before the deploy step.
				enqueue := mcp.Step(fmt.Sprintf(`daemon action=enqueue task_id=<id> release_id=%s`, releaseID), "Dispatch tasks to the available async execution lanes")
				actions = append(actions[:3], append([]mcp.ActionStep{enqueue}, actions[3:]...)...)
			}
			guidance += fmt.Sprintf("\n\n%s", lanes.Summary())
			guidance += fmt.Sprintf("\n\n%s", laneUsageGuidance(lanes))
		}
		return mcp.PatternGuidance{
			NextStepRequired: true,
			StepNumber:       1,
			TotalSteps:       len(actions),
			RequiredActions:  actions,
			Guidance:         guidance,
		}
	case "deployed":
		actions := []mcp.ActionStep{
			mcp.Step(codeCmd("review", `code_files="<release files>"`, `guidance="<what shipped>"`), "Run local code review on release artifacts; an unscoped review is a post-deploy diagnostic, and the deploy gate reads the release-scoped review recorded while the release is in_progress"),
			mcp.Step("", "Fix blockers and record a disposition for every other finding; stop at the review budget"),
			mcp.Step(knowledgeSearch, "If a finding needs human input, check KB for prior guidance first"),
			mcp.Step("", "If no KB guidance exists, present 3 options to the human, then record their decision in KB"),
			mcp.Step("", "Commit and push all changes"),
		}
		return mcp.PatternGuidance{
			NextStepRequired: false,
			StepNumber:       1,
			TotalSteps:       len(actions),
			RequiredActions:  actions,
			Guidance: fmt.Sprintf("Release '%s' deployed. Run one code review on the artifacts: fix blockers — CRITICAL findings, or HIGH security, isolation, or data-loss findings on the user's real path — and record a disposition for every other finding (fixed, refuted with evidence, or deferred to a backlog task with a named test). "+
				"Do not run review rounds past the review budget; if a blocker remains, stop and bring a scope decision (cut, fail closed, defer or split) to the operator. "+
				"If anything needs human input, first search the knowledge base "+
				"(%s) for prior guidance. If none exists, stop and present the human with 3 options, "+
				"then record their decision (%s). Then commit.", releaseName, knowledgeSearch, knowledgeDecide),
			SuggestedCommitMessage: fmt.Sprintf("release: deploy %s", releaseName),
		}
	case "cancelled":
		actions := []mcp.ActionStep{
			mcp.Step("", "Review tasks assigned to this cancelled release"),
			mcp.Step("", "Reassign tasks to another release or cancel them"),
		}
		return mcp.PatternGuidance{
			NextStepRequired: true,
			StepNumber:       1,
			TotalSteps:       len(actions),
			RequiredActions:  actions,
			Guidance:         fmt.Sprintf("Release '%s' cancelled. Review assigned tasks — reassign to other releases or cancel them to avoid orphaned work.", releaseName),
		}
	case "archived":
		return mcp.PatternGuidance{
			StepNumber:      1,
			RequiredActions: []mcp.ActionStep{},
			Guidance:        fmt.Sprintf("Release '%s' is archived and no longer active.", releaseName),
		}
	default:
		slog.Warn("ReleaseStatusGuidance: unrecognized release status",
			"release_id", releaseID, "status", status)
		return mcp.PatternGuidance{
			StepNumber:      1,
			TotalSteps:      0,
			RequiredActions: []mcp.ActionStep{},
			Guidance:        fmt.Sprintf("Release '%s' status: %s.", releaseName, status),
		}
	}
}

// ReleaseNotInProgressHint builds guidance to transition a still-"planned"
// release to in_progress when work has already started. The caller passes the
// planned release (nil when not planned) and the hasActiveWork flag.
func ReleaseNotInProgressHint(planned *ReleaseRef, hasActiveWork bool) (mcp.PatternGuidance, bool) {
	if planned == nil || !hasActiveWork {
		return mcp.PatternGuidance{}, false
	}

	actions := []mcp.ActionStep{
		mcp.Step(releaseCmd("update", "id="+planned.ID, "status=in_progress"),
			"Transition release to in_progress — work has already started"),
	}
	return mcp.PatternGuidance{
		NextStepRequired: true,
		StepNumber:       1,
		TotalSteps:       1,
		RequiredActions:  actions,
		Guidance: fmt.Sprintf("Release '%s' is still 'planned' but has active tasks. "+
			"Transition it to in_progress so the workflow guidance activates "+
			"(agent spawning, parallelization hints, review gates).", planned.Name),
	}, true
}

// --- Worker-awareness lane hints ---

// WorkerAvailableHint builds guidance surfacing the currently-visible execution
// lanes for an in_progress release on a task-list response. The lanes snapshot
// is host-sourced (the host owns the live worker-listing path and pushes it in);
// this builder renders the SDLC-aware next steps. When an async lane (remote or
// cloud) is available it prepends a daemon enqueue step.
func WorkerAvailableHint(releaseID, releaseName string, lanes mcp.WorkerLaneSnapshot) mcp.PatternGuidance {
	actions := []mcp.ActionStep{
		mcp.Step(`worker action=list view=execution`, "Check worker status and capacity"),
	}
	if lanes.RemoteOnline > 0 || lanes.CloudDispatch {
		actions = append([]mcp.ActionStep{
			mcp.Step(fmt.Sprintf(`daemon action=enqueue task_id=<id> release_id=%s`, releaseID), "Dispatch a task to an available async execution lane"),
		}, actions...)
	}
	return mcp.PatternGuidance{
		NextStepRequired: false,
		StepNumber:       1,
		TotalSteps:       len(actions),
		RequiredActions:  actions,
		Guidance: fmt.Sprintf("%s For release '%s', use local engines for quick tasks, remote workers for parallel burndown, and push-based remote dispatch for serverless burst when that lane is available.",
			lanes.Summary(), releaseName),
	}
}

// firstWorkerLaneSnapshot returns the first non-empty snapshot from the variadic
// optional argument, or the zero value when none are present/non-empty.
func firstWorkerLaneSnapshot(snapshots []mcp.WorkerLaneSnapshot) mcp.WorkerLaneSnapshot {
	for _, snapshot := range snapshots {
		if !snapshot.Empty() {
			return snapshot
		}
	}
	return mcp.WorkerLaneSnapshot{}
}

// laneUsageGuidance renders per-lane usage advice for the visible lanes.
func laneUsageGuidance(lanes mcp.WorkerLaneSnapshot) string {
	parts := make([]string, 0, 3)
	if len(lanes.LocalEngines) > 0 {
		parts = append(parts, "Use local engines for quick tasks that benefit from immediate feedback.")
	}
	if lanes.RemoteOnline > 0 {
		parts = append(parts, "Use remote workers for parallel burndown of independent tasks.")
	}
	if lanes.CloudDispatch {
		parts = append(parts, "Use push-based remote dispatch for serverless burst capacity when local and remote lanes are saturated.")
	}
	return strings.Join(parts, " ")
}
