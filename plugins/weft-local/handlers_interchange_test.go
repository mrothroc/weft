package weftlocal

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestInterchangeHandlersProjectRoundTrip(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	createdProjects := make([]*model.Project, 0, 3)
	for _, req := range []model.CreateProject{
		{Name: "Project One", Description: "first", Priority: "high", ProcessName: "software-engineering"},
		{Name: "Project Two", Description: "second", Priority: "low", ProcessName: "simple-pipeline"},
		// A portable "you own your data" export must include archived
		// projects too — dropping them would silently lose data (and orphan
		// any release whose parent project is archived).
		{Name: "Archived Project", Description: "included", Status: "archived", Priority: "medium"},
	} {
		project, err := p.services.entity.Projects.Create(ctx, req)
		if err != nil {
			t.Fatalf("Create project %q: %v", req.Name, err)
		}
		createdProjects = append(createdProjects, project)
	}
	allSourceIDs := map[string]bool{
		createdProjects[0].ID: true,
		createdProjects[1].ID: true,
		createdProjects[2].ID: true, // archived — must NOT be dropped
	}

	output := filepath.Join(t.TempDir(), "weft-export.json")
	exportResult, err := p.HandleRequest(ctx, "export", mustMarshal(t, map[string]any{
		"action": "export",
		"output": output,
	}))
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	var exported struct {
		Exported int    `json:"exported"`
		Path     string `json:"path"`
	}
	if err := json.Unmarshal(exportResult, &exported); err != nil {
		t.Fatalf("unmarshal export result: %v", err)
	}
	if exported.Exported != len(allSourceIDs) {
		t.Fatalf("exported = %d, want %d", exported.Exported, len(allSourceIDs))
	}
	if exported.Path != output {
		t.Fatalf("path = %q, want %q", exported.Path, output)
	}

	importResult, err := p.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import",
		"file":   output,
	}))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	var imported struct {
		Imported       int                       `json:"imported"`
		SourceToTarget syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(importResult, &imported); err != nil {
		t.Fatalf("unmarshal import result: %v", err)
	}
	if imported.Imported != len(allSourceIDs) {
		t.Fatalf("imported = %d, want %d", imported.Imported, len(allSourceIDs))
	}
	if len(imported.SourceToTarget) != len(allSourceIDs) {
		t.Fatalf("source_to_target length = %d, want %d", len(imported.SourceToTarget), len(allSourceIDs))
	}
	for sourceID, targetID := range imported.SourceToTarget {
		if !allSourceIDs[sourceID] {
			t.Fatalf("unexpected source id in map: %q", sourceID)
		}
		if targetID == "" {
			t.Fatalf("target id for source %q is empty", sourceID)
		}
		if targetID == sourceID {
			t.Fatalf("target id for source %q was not fresh", sourceID)
		}
		if _, err := p.services.entity.Projects.Get(ctx, targetID); err != nil {
			t.Fatalf("get imported project %q: %v", targetID, err)
		}
	}
}

func TestInterchangeSupersededDecisionRoundTrip(t *testing.T) {
	source := testPlugin(t)
	target := testPlugin(t)
	ctx := context.Background()

	project, err := source.services.entity.Projects.Create(ctx, model.CreateProject{
		Name: "Supersession round trip", ProcessName: model.TaskProcessName,
	})
	if err != nil {
		t.Fatalf("Create project: %v", err)
	}
	// Create the replacement first so the export's newest-first decision order
	// places the superseded target before the decision its pointer names. Import
	// must resolve that forward reference without depending on record order.
	replacement, err := source.services.knowledge.Decisions.Create(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "Current replacement decision",
		Rationale:    "Keep current decisions available",
		DecisionType: model.DecisionTypeArchitectural,
		DecidedBy:    model.DecidedByHuman,
	})
	if err != nil {
		t.Fatalf("Create replacement decision: %v", err)
	}
	oldDecision, err := source.services.knowledge.Decisions.Create(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "Retained original decision",
		Description:  "body that must survive export and import",
		DecisionType: model.DecisionTypeArchitectural,
		Rationale:    "old citations must remain useful",
		Alternatives: []string{"delete it", "leave it current"},
		DecidedBy:    model.DecidedByAgent,
		ImpactLevel:  "critical",
		Confidence:   0.87,
	})
	if err != nil {
		t.Fatalf("Create old decision: %v", err)
	}
	if _, err := source.services.knowledge.Knowledge.Relate(ctx, model.CreateRelationship{
		SourceID:     replacement.ID,
		SourceType:   string(syncinterchange.EntityDecision),
		TargetID:     oldDecision.ID,
		TargetType:   string(syncinterchange.EntityDecision),
		RelationType: model.RelationTypeSupersedes,
		Description:  "corrects the retained original",
	}); err != nil {
		t.Fatalf("Supersede old decision: %v", err)
	}

	output := filepath.Join(t.TempDir(), "superseded-decision.json")
	if _, err := source.HandleRequest(ctx, "export", mustMarshal(t, map[string]any{
		"action": "export", "output": output,
	})); err != nil {
		t.Fatalf("Export: %v", err)
	}
	exported := readExportedEnvelope(t, output)
	var exportedOld *syncinterchange.Decision
	oldIndex := -1
	replacementIndex := -1
	for i := range exported.Decisions {
		if exported.Decisions[i].SourceID == oldDecision.ID {
			exportedOld = &exported.Decisions[i]
			oldIndex = i
		}
		if exported.Decisions[i].SourceID == replacement.ID {
			replacementIndex = i
		}
	}
	if exportedOld == nil {
		t.Fatalf("exported decisions omit old decision %q", oldDecision.ID)
	}
	if exportedOld.SupersededBy != replacement.ID {
		t.Fatalf("exported old superseded_by = %q, want %q", exportedOld.SupersededBy, replacement.ID)
	}
	if replacementIndex < 0 || oldIndex >= replacementIndex {
		t.Fatalf("fixture does not exercise a forward decision reference: old index=%d replacement index=%d", oldIndex, replacementIndex)
	}
	// Older interchange envelopes can omit rationale and attribution.
	exported.Decisions[replacementIndex].Rationale = ""
	exported.Decisions[replacementIndex].DecidedBy = ""
	legacy, err := syncinterchange.Marshal(exported)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(output, legacy, 0o600); err != nil {
		t.Fatal(err)
	}

	importResult, err := target.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import", "file": output,
	}))
	if err != nil {
		t.Fatalf("Import superseded decision export: %v", err)
	}
	var imported struct {
		SourceToTarget syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(importResult, &imported); err != nil {
		t.Fatalf("Unmarshal import result: %v", err)
	}

	oldTargetID := requireTargetID(t, imported.SourceToTarget, oldDecision.ID)
	replacementTargetID := requireTargetID(t, imported.SourceToTarget, replacement.ID)
	restored, err := target.services.knowledge.Decisions.Get(ctx, replacementTargetID)
	if err != nil {
		t.Fatalf("Get imported legacy decision: %v", err)
	}
	if restored.Rationale != "" || restored.DecidedBy != model.DecidedByHuman {
		t.Fatalf("legacy replay rationale = %q, attribution = %q", restored.Rationale, restored.DecidedBy)
	}
	got, err := target.services.knowledge.Decisions.Get(ctx, oldTargetID)
	if err != nil {
		t.Fatalf("Get imported old decision: %v", err)
	}
	if got.Status != model.DecisionStatusSuperseded {
		t.Fatalf("imported old status = %q, want %q", got.Status, model.DecisionStatusSuperseded)
	}
	if got.SupersededBy != replacementTargetID {
		t.Fatalf("imported old superseded_by = %q, want %q", got.SupersededBy, replacementTargetID)
	}
	if got.Title != oldDecision.Title || got.Description != oldDecision.Description ||
		got.DecisionType != oldDecision.DecisionType || got.Rationale != oldDecision.Rationale ||
		!reflect.DeepEqual(got.Alternatives, oldDecision.Alternatives) || got.DecidedBy != oldDecision.DecidedBy ||
		got.ImpactLevel != oldDecision.ImpactLevel || got.Confidence != oldDecision.Confidence {
		t.Fatalf("imported old body = %#v, want %#v", got, oldDecision)
	}
	history, err := target.store.ListDecisionHistory(ctx, storage.HistoryFilter{DecisionID: oldTargetID, Limit: 10})
	if err != nil {
		t.Fatalf("List imported old history: %v", err)
	}
	if len(history) != 0 {
		t.Fatalf("interchange restore synthesized history: %#v", history)
	}

	rels, err := target.store.ListRelationships(ctx, storage.KnowledgeRelFilter{
		SourceID: replacementTargetID, TargetID: oldTargetID, RelationType: model.RelationTypeSupersedes,
	})
	if err != nil {
		t.Fatalf("List imported supersedes relationship: %v", err)
	}
	if len(rels) != 1 {
		t.Fatalf("imported supersedes relationships = %#v, want exactly one", rels)
	}
	if rels[0].Description != "corrects the retained original" {
		t.Fatalf("imported supersedes description = %q, want exported description", rels[0].Description)
	}
}

func prepareInterchangeCompletion(t *testing.T, source *Plugin, id string) {
	t.Helper()
	for _, command := range []service.TaskTransitionCommand{
		{Status: model.TaskStatusClaimed, ClaimedBy: "fixture-owner"},
		{Status: model.TaskStatusInProgress},
	} {
		if _, err := source.services.entity.Tasks.TransitionTask(t.Context(), id, command); err != nil {
			t.Fatal(err)
		}
	}
}

// TestInterchangeImportPreservesCompletedAt asserts that exporting a completed
// task and importing it into a fresh store preserves the task's ORIGINAL
// CompletedAt rather than re-stamping it to import time. This is the P6
// data-portability fidelity guarantee: a "you own your data" round-trip must
// not silently rewrite completion history. The source task's CompletedAt is
// set to a fixed instant well in the past so a re-stamp at import time would be
// trivially observable (it would land near time.Now()).
func TestInterchangeImportPreservesCompletedAt(t *testing.T) {
	source := testPlugin(t)
	target := testPlugin(t)
	ctx := context.Background()

	project, err := source.services.entity.Projects.Create(ctx, model.CreateProject{
		Name:        "CompletedAt Fidelity Project",
		Description: "portable completion history",
		Priority:    "high",
		ProcessName: model.TaskProcessName,
	})
	if err != nil {
		t.Fatalf("Create project: %v", err)
	}

	task, err := source.services.entity.Tasks.Create(ctx, model.CreateTask{
		ProjectID:   project.ID,
		Title:       "Completed task",
		Description: "finished long ago",
		Priority:    "medium",
	})
	if err != nil {
		t.Fatalf("Create task: %v", err)
	}

	// A fixed, clearly-in-the-past completion instant. Truncated to microseconds
	// so the assertion is robust to the SQLite RFC3339 round-trip precision.
	prepareInterchangeCompletion(t, source, task.ID)
	originalCompletedAt := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	task, err = source.services.entity.Tasks.TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: model.TaskStatusCompleted, Reason: "test fixture completed", Force: true, CompletedAt: &originalCompletedAt})
	if err != nil {
		t.Fatalf("Complete task: %v", err)
	}
	if task.CompletedAt == nil || !task.CompletedAt.Equal(originalCompletedAt) {
		t.Fatalf("source CompletedAt = %v, want %v", task.CompletedAt, originalCompletedAt)
	}

	output := filepath.Join(t.TempDir(), "completedat-export.json")
	if _, err := source.HandleRequest(ctx, "export", mustMarshal(t, map[string]any{
		"action": "export",
		"output": output,
	})); err != nil {
		t.Fatalf("export: %v", err)
	}

	importResult, err := target.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import",
		"file":   output,
	}))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	var imported struct {
		SourceToTarget syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(importResult, &imported); err != nil {
		t.Fatalf("unmarshal import result: %v", err)
	}

	taskTargetID := requireTargetID(t, imported.SourceToTarget, task.ID)
	importedTask, err := target.services.entity.Tasks.Get(ctx, taskTargetID)
	if err != nil {
		t.Fatalf("Get imported task: %v", err)
	}
	if importedTask.Status != model.TaskStatusCompleted {
		t.Fatalf("imported task status = %q, want %q", importedTask.Status, model.TaskStatusCompleted)
	}
	if importedTask.CompletedAt == nil {
		t.Fatalf("imported task CompletedAt is nil, want %v", originalCompletedAt)
	}
	if !importedTask.CompletedAt.Equal(originalCompletedAt) {
		t.Fatalf("imported CompletedAt = %v, want %v (must preserve original, not re-stamp to import time)",
			importedTask.CompletedAt, originalCompletedAt)
	}
}

func TestInterchangeImportNoFabricatedAuditEntries(t *testing.T) {
	source := testPlugin(t)
	target := testPlugin(t)
	ctx := context.Background()

	project, err := source.services.entity.Projects.Create(ctx, model.CreateProject{
		Name:        "Audit Fidelity Project",
		Description: "portable audit history",
		Priority:    "medium",
		ProcessName: model.TaskProcessName,
	})
	if err != nil {
		t.Fatalf("Create project: %v", err)
	}

	task, err := source.services.entity.Tasks.Create(ctx, model.CreateTask{
		ProjectID: project.ID,
		Title:     "Completed with historical work logs",
		Priority:  "medium",
	})
	if err != nil {
		t.Fatalf("Create task: %v", err)
	}
	prepareInterchangeCompletion(t, source, task.ID)
	completedAt := time.Date(2026, 6, 12, 13, 14, 15, 0, time.UTC)
	task, err = source.services.entity.Tasks.TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: model.TaskStatusCompleted, Reason: "source fixture completed", Force: true, CompletedAt: &completedAt})
	if err != nil {
		t.Fatalf("Complete task: %v", err)
	}

	workLogTimes := []time.Time{
		time.Date(2026, 6, 12, 10, 0, 0, 0, time.UTC),
		time.Date(2026, 6, 12, 11, 0, 0, 0, time.UTC),
	}
	wantWorkLogs := []model.WorkLog{
		{AgentName: "agent-alpha", EventType: model.WorkLogEventProgress, Summary: "first historical log", CreatedAt: workLogTimes[0]},
		{AgentName: "agent-beta", EventType: model.WorkLogEventComplete, Summary: "second historical log", CreatedAt: workLogTimes[1]},
	}
	for _, want := range wantWorkLogs {
		createdAt := want.CreatedAt
		if _, err := source.store.CreateWorkLog(ctx, model.CreateWorkLog{
			TaskID:    task.ID,
			AgentName: want.AgentName,
			EventType: want.EventType,
			Summary:   want.Summary,
			CreatedAt: &createdAt,
		}); err != nil {
			t.Fatalf("CreateWorkLog %q: %v", want.Summary, err)
		}
	}

	output := filepath.Join(t.TempDir(), "audit-fidelity-export.json")
	if _, err := source.HandleRequest(ctx, "export", mustMarshal(t, map[string]any{
		"action": "export",
		"output": output,
	})); err != nil {
		t.Fatalf("export: %v", err)
	}

	importResult, err := target.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import",
		"file":   output,
	}))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	var imported struct {
		SourceToTarget syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(importResult, &imported); err != nil {
		t.Fatalf("unmarshal import result: %v", err)
	}

	taskTargetID := requireTargetID(t, imported.SourceToTarget, task.ID)
	workLogs, err := target.store.ListWorkLogs(ctx, storage.WorkLogFilter{TaskID: taskTargetID})
	if err != nil {
		t.Fatalf("ListWorkLogs: %v", err)
	}
	if len(workLogs) != len(wantWorkLogs) {
		t.Fatalf("work log count = %d, want %d: %#v", len(workLogs), len(wantWorkLogs), workLogs)
	}
	gotBySummary := make(map[string]model.WorkLog, len(workLogs))
	for _, got := range workLogs {
		gotBySummary[got.Summary] = got
	}
	for _, want := range wantWorkLogs {
		got, ok := gotBySummary[want.Summary]
		if !ok {
			t.Fatalf("missing imported work log summary %q; got %#v", want.Summary, workLogs)
		}
		if got.AgentName != want.AgentName || got.EventType != want.EventType || !got.CreatedAt.Equal(want.CreatedAt) {
			t.Fatalf("work log %q = %#v, want agent=%q event=%q created_at=%s",
				want.Summary, got, want.AgentName, want.EventType, want.CreatedAt.Format(time.RFC3339Nano))
		}
	}

	transitions, err := target.services.entity.Tasks.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: taskTargetID})
	if err != nil {
		t.Fatalf("ListStatusTransitions: %v", err)
	}
	if len(transitions) != 0 {
		t.Fatalf("status transition count = %d, want 0 (interchange carries no status history): %#v", len(transitions), transitions)
	}
}

func TestInterchangeHandlersFullGraphRoundTrip(t *testing.T) {
	source := testPluginWithEscalationStore(t)
	target := testPluginWithEscalationStore(t)
	ctx := context.Background()

	project, err := source.services.entity.Projects.Create(ctx, model.CreateProject{
		Name:        "Full Graph Project",
		Description: "portable project",
		Priority:    "high",
		ProcessName: model.TaskProcessName,
	})
	if err != nil {
		t.Fatalf("Create project: %v", err)
	}

	reviewedAt := time.Date(2026, 6, 8, 10, 30, 0, 0, time.UTC)
	releasePrereq, err := source.services.entity.Releases.Create(ctx, model.CreateRelease{
		ProjectID:   project.ID,
		Name:        "Prereq Release",
		Description: "ship first",
		Status:      string(model.ReleaseStatusPlanned),
		Labels:      []string{"train:p6", "kind:prereq"},
		ReviewedAt:  &reviewedAt,
		SourceSHA:   "sha-prereq",
	})
	if err != nil {
		t.Fatalf("Create prereq release: %v", err)
	}
	releaseMain, err := source.services.entity.Releases.Create(ctx, model.CreateRelease{
		ProjectID:   project.ID,
		Name:        "Main Release",
		Description: "ship second",
		Status:      string(model.ReleaseStatusInProgress),
		Labels:      []string{"train:p6", "kind:main"},
		ReviewedAt:  &reviewedAt,
		SourceSHA:   "sha-main",
	})
	if err != nil {
		t.Fatalf("Create main release: %v", err)
	}

	dueDate := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
	epic, err := source.services.entity.Epics.Create(ctx, model.CreateEpic{
		ProjectID:          project.ID,
		Name:               "Portable Epic",
		Description:        "epic description",
		Status:             "active",
		Priority:           7,
		DueDate:            &dueDate,
		AcceptanceCriteria: "epic acceptance",
	})
	if err != nil {
		t.Fatalf("Create epic: %v", err)
	}
	journey, err := source.services.entity.Journeys.Create(ctx, model.CreateJourney{
		EpicID:      epic.ID,
		Name:        "Portable Journey",
		Description: "journey description",
		Status:      "active",
		Priority:    8,
		DueDate:     &dueDate,
	})
	if err != nil {
		t.Fatalf("Create journey: %v", err)
	}

	blockerTask, err := source.services.entity.Tasks.Create(ctx, model.CreateTask{
		ProjectID:          project.ID,
		EpicID:             epic.ID,
		JourneyID:          journey.ID,
		ReleaseID:          releasePrereq.ID,
		Title:              "Prerequisite task",
		Description:        "must complete first",
		AcceptanceCriteria: "blocker accepted",
		Priority:           "medium",
		AssignedTo:         "agent-beta",
		EstimatedHours:     1.5,
	})
	if err != nil {
		t.Fatalf("Create blocker task: %v", err)
	}
	task, err := source.services.entity.Tasks.Create(ctx, model.CreateTask{
		ProjectID:          project.ID,
		EpicID:             epic.ID,
		JourneyID:          journey.ID,
		ReleaseID:          releaseMain.ID,
		Title:              "Primary task",
		Description:        "round-trip task",
		AcceptanceCriteria: "task accepted",
		Priority:           "critical",
		AssignedTo:         "agent-alpha",
		EstimatedHours:     3.25,
	}, releaseAdditionFixtureApproval())
	if err != nil {
		t.Fatalf("Create primary task: %v", err)
	}
	prepareInterchangeCompletion(t, source, task.ID)
	taskCompletedAt := time.Date(2026, 6, 9, 14, 15, 16, 0, time.UTC)
	task, err = source.services.entity.Tasks.TransitionTask(ctx, task.ID, service.TaskTransitionCommand{Status: model.TaskStatusCompleted, Reason: "test fixture completed", Force: true, CompletedAt: &taskCompletedAt})
	if err != nil {
		t.Fatalf("Complete primary task: %v", err)
	}

	design, err := source.services.workflow.Designs.Create(ctx, model.CreateDesign{
		TaskID:  task.ID,
		Content: validInterchangeDesignContent(),
	})
	if err != nil {
		t.Fatalf("Create design: %v", err)
	}
	approved := string(model.DesignStatusApproved)
	// Portability preserves historical status without granting new authority.
	err = source.Store().WithTx(ctx, func(tx storage.Store) error {
		var err error
		design, err = tx.(storage.HistoricalDesignWriter).RestoreHistoricalDesign(ctx, design.ID, model.UpdateDesign{Status: &approved, ReviewedAt: &reviewedAt})
		return err
	})
	if err != nil {
		t.Fatalf("Approve design: %v", err)
	}

	decision, err := source.services.knowledge.Decisions.Create(ctx, model.CreateDecision{
		ProjectID:    project.ID,
		Title:        "Use portable interchange",
		Description:  "decision description",
		DecisionType: model.DecisionTypeTechnical,
		Status:       model.DecisionStatusApproved,
		Rationale:    "keeps stores movable",
		Alternatives: []string{"manual SQL", "cloud-only export"},
		DecidedBy:    model.DecidedByAgent,
		ImpactLevel:  "high",
		Confidence:   0.92,
	})
	if err != nil {
		t.Fatalf("Create decision: %v", err)
	}
	rel, err := source.services.knowledge.Knowledge.Relate(ctx, model.CreateRelationship{
		SourceID:     task.ID,
		SourceType:   string(syncinterchange.EntityTask),
		TargetID:     releaseMain.ID,
		TargetType:   string(syncinterchange.EntityRelease),
		RelationType: model.RelationTypeRelated,
		Description:  "task implements release",
	})
	if err != nil {
		t.Fatalf("Create knowledge relationship: %v", err)
	}
	fixedPast := time.Date(2025, 3, 4, 5, 6, 7, 0, time.UTC)
	workLog, err := source.store.CreateWorkLog(ctx, model.CreateWorkLog{
		TaskID:    task.ID,
		AgentName: "agent-alpha",
		EventType: model.WorkLogEventProgress,
		Summary:   "made progress",
		CreatedAt: &fixedPast,
	})
	if err != nil {
		t.Fatalf("Create work log: %v", err)
	}
	relToWorkLog, err := source.services.knowledge.Knowledge.Relate(ctx, model.CreateRelationship{
		SourceID:     task.ID,
		SourceType:   string(syncinterchange.EntityTask),
		TargetID:     workLog.ID,
		TargetType:   string(syncinterchange.EntityWorkLog),
		RelationType: model.RelationTypeRelated,
		Description:  "task generated work log",
	})
	if err != nil {
		t.Fatalf("Create work-log knowledge relationship: %v", err)
	}
	esc, err := testConcreteEscalationStore(t, source).CreateEscalation(ctx, &escalation.Escalation{
		TaskID:         task.ID,
		Question:       "Choose deployment window",
		Options:        []string{"now", "later"},
		Metadata:       map[string]string{"severity": "medium"},
		ExecutorName:   "codex",
		ContextSummary: "release decision needed",
	})
	if err != nil {
		t.Fatalf("Create escalation: %v", err)
	}
	// Resolve the escalation so the full-graph round-trip exercises resolved-state
	// fidelity (resolved_at / answer / resolved_by), not just a pending escalation.
	if _, err := source.escStore.ResolveEscalation(ctx, esc.ID, "now", "operator-jane"); err != nil {
		t.Fatalf("Resolve escalation: %v", err)
	}
	resolvedEsc, err := testConcreteEscalationStore(t, source).GetEscalation(ctx, esc.ID)
	if err != nil {
		t.Fatalf("Get resolved escalation: %v", err)
	}
	if resolvedEsc.ResolvedAt == nil {
		t.Fatal("resolved escalation has nil ResolvedAt")
	}
	taskDep, err := source.services.entity.TaskDeps.AddDependency(ctx, model.CreateTaskDependency{
		TaskID:          task.ID,
		DependsOnTaskID: blockerTask.ID,
	})
	if err != nil {
		t.Fatalf("Create task dependency: %v", err)
	}
	releaseDep, err := source.services.entity.ReleaseDeps.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID:          releaseMain.ID,
		DependsOnReleaseID: releasePrereq.ID,
	})
	if err != nil {
		t.Fatalf("Create release dependency: %v", err)
	}

	expectedCounts := map[string]int{
		"projects":             1,
		"releases":             2,
		"epics":                1,
		"journeys":             1,
		"tasks":                2,
		"designs":              1,
		"decisions":            1,
		"knowledge":            2,
		"work_logs":            1,
		"escalations":          1,
		"task_dependencies":    1,
		"release_dependencies": 1,
	}
	expectedTotal := totalTestInterchangeCount(expectedCounts)

	output := filepath.Join(t.TempDir(), "full-graph-export.json")
	exportResult, err := source.HandleRequest(ctx, "export", mustMarshal(t, map[string]any{
		"action": "export",
		"output": output,
	}))
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	var exported struct {
		Exported int            `json:"exported"`
		Path     string         `json:"path"`
		Counts   map[string]int `json:"counts"`
	}
	if err := json.Unmarshal(exportResult, &exported); err != nil {
		t.Fatalf("unmarshal export result: %v", err)
	}
	if exported.Exported != expectedTotal {
		t.Fatalf("exported = %d, want %d", exported.Exported, expectedTotal)
	}
	assertInterchangeCounts(t, exported.Counts, expectedCounts)

	importResult, err := target.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import",
		"file":   output,
	}))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	var imported struct {
		Imported        int                       `json:"imported"`
		AlreadyImported bool                      `json:"already_imported"`
		SourceToTarget  syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(importResult, &imported); err != nil {
		t.Fatalf("unmarshal import result: %v", err)
	}
	if imported.Imported != expectedTotal {
		t.Fatalf("imported = %d, want %d", imported.Imported, expectedTotal)
	}
	if imported.AlreadyImported {
		t.Fatal("first import already_imported = true, want false")
	}
	if len(imported.SourceToTarget) != expectedTotal {
		t.Fatalf("source_to_target length = %d, want %d", len(imported.SourceToTarget), expectedTotal)
	}
	for _, id := range []string{
		project.ID, releasePrereq.ID, releaseMain.ID, epic.ID, journey.ID,
		blockerTask.ID, task.ID, design.ID, decision.ID, rel.ID, relToWorkLog.ID, workLog.ID,
		esc.ID, taskDep.ID, releaseDep.ID,
	} {
		targetID := requireTargetID(t, imported.SourceToTarget, id)
		if id == esc.ID {
			if targetID != id {
				t.Fatalf("target id for escalation source %q = %q, want preserved source id", id, targetID)
			}
			continue
		}
		if targetID == id {
			t.Fatalf("target id for source %q was not fresh", id)
		}
	}

	projectTargetID := requireTargetID(t, imported.SourceToTarget, project.ID)
	releasePrereqTargetID := requireTargetID(t, imported.SourceToTarget, releasePrereq.ID)
	releaseMainTargetID := requireTargetID(t, imported.SourceToTarget, releaseMain.ID)
	epicTargetID := requireTargetID(t, imported.SourceToTarget, epic.ID)
	journeyTargetID := requireTargetID(t, imported.SourceToTarget, journey.ID)
	blockerTaskTargetID := requireTargetID(t, imported.SourceToTarget, blockerTask.ID)
	taskTargetID := requireTargetID(t, imported.SourceToTarget, task.ID)
	designTargetID := requireTargetID(t, imported.SourceToTarget, design.ID)
	decisionTargetID := requireTargetID(t, imported.SourceToTarget, decision.ID)
	workLogTargetID := requireTargetID(t, imported.SourceToTarget, workLog.ID)
	escTargetID := requireTargetID(t, imported.SourceToTarget, esc.ID)

	importedProject, err := target.services.entity.Projects.Get(ctx, projectTargetID)
	if err != nil {
		t.Fatalf("Get imported project: %v", err)
	}
	if importedProject.Name != project.Name || importedProject.ProcessName != project.ProcessName {
		t.Fatalf("imported project mismatch: got %#v, want name=%q process=%q", importedProject, project.Name, project.ProcessName)
	}

	importedMainRelease, err := target.services.entity.Releases.Get(ctx, releaseMainTargetID)
	if err != nil {
		t.Fatalf("Get imported main release: %v", err)
	}
	if importedMainRelease.ProjectID != projectTargetID {
		t.Fatalf("release project_id = %q, want %q", importedMainRelease.ProjectID, projectTargetID)
	}
	if importedMainRelease.Status != releaseMain.Status || importedMainRelease.SourceSHA != releaseMain.SourceSHA {
		t.Fatalf("release fields not preserved: got status=%q sha=%q", importedMainRelease.Status, importedMainRelease.SourceSHA)
	}

	importedEpic, err := target.services.entity.Epics.Get(ctx, epicTargetID)
	if err != nil {
		t.Fatalf("Get imported epic: %v", err)
	}
	if importedEpic.ProjectID != projectTargetID {
		t.Fatalf("epic project_id = %q, want %q", importedEpic.ProjectID, projectTargetID)
	}
	importedJourney, err := target.services.entity.Journeys.Get(ctx, journeyTargetID)
	if err != nil {
		t.Fatalf("Get imported journey: %v", err)
	}
	if importedJourney.EpicID != epicTargetID {
		t.Fatalf("journey epic_id = %q, want %q", importedJourney.EpicID, epicTargetID)
	}

	importedTask, err := target.services.entity.Tasks.Get(ctx, taskTargetID)
	if err != nil {
		t.Fatalf("Get imported task: %v", err)
	}
	if importedTask.ProjectID != projectTargetID || importedTask.EpicID != epicTargetID ||
		importedTask.JourneyID != journeyTargetID || importedTask.ReleaseID != releaseMainTargetID {
		t.Fatalf("task refs = project:%q epic:%q journey:%q release:%q, want %q/%q/%q/%q",
			importedTask.ProjectID, importedTask.EpicID, importedTask.JourneyID, importedTask.ReleaseID,
			projectTargetID, epicTargetID, journeyTargetID, releaseMainTargetID)
	}
	if importedTask.Status != task.Status {
		t.Fatalf("task status = %q, want %q", importedTask.Status, task.Status)
	}
	if importedTask.CompletedAt == nil || !importedTask.CompletedAt.Equal(taskCompletedAt) {
		t.Fatalf("task CompletedAt = %v, want preserved original %v", importedTask.CompletedAt, taskCompletedAt)
	}

	importedHistory, err := target.services.entity.Tasks.ListTaskStatusHistory(ctx, storage.StatusLogFilter{TaskID: taskTargetID})
	if err != nil || len(importedHistory) != 0 {
		t.Fatalf("historical import wrote task history: %+v, %v", importedHistory, err)
	}

	importedDesign, err := target.services.workflow.Designs.Get(ctx, designTargetID)
	if err != nil {
		t.Fatalf("Get imported design: %v", err)
	}
	if importedDesign.TaskID != taskTargetID {
		t.Fatalf("design task_id = %q, want %q", importedDesign.TaskID, taskTargetID)
	}
	if importedDesign.Status != design.Status {
		t.Fatalf("design status = %q, want %q", importedDesign.Status, design.Status)
	}

	importedDecision, err := target.services.knowledge.Decisions.Get(ctx, decisionTargetID)
	if err != nil {
		t.Fatalf("Get imported decision: %v", err)
	}
	if importedDecision.ProjectID != projectTargetID {
		t.Fatalf("decision project_id = %q, want %q", importedDecision.ProjectID, projectTargetID)
	}
	if importedDecision.Status != decision.Status {
		t.Fatalf("decision status = %q, want %q; must preserve original, not revert to backend default", importedDecision.Status, decision.Status)
	}
	if importedDecision.ImpactLevel != "high" {
		t.Fatalf("decision impact_level = %q, want high; must preserve original, not revert to backend default", importedDecision.ImpactLevel)
	}
	if importedDecision.Confidence != 0.92 {
		t.Fatalf("decision confidence = %v, want 0.92; must preserve original, not revert to backend default", importedDecision.Confidence)
	}

	relationships, err := target.store.ListRelationships(ctx, storage.KnowledgeRelFilter{SourceID: taskTargetID})
	if err != nil {
		t.Fatalf("List imported knowledge relationships: %v", err)
	}
	if len(relationships) != 2 {
		t.Fatalf("knowledge relationship count = %d, want 2", len(relationships))
	}
	foundReleaseRel := false
	foundWorkLogRel := false
	for _, relationship := range relationships {
		if relationship.TargetID == releaseMainTargetID && relationship.TargetType == string(syncinterchange.EntityRelease) {
			foundReleaseRel = true
		}
		if relationship.TargetID == workLogTargetID && relationship.TargetType == string(syncinterchange.EntityWorkLog) {
			foundWorkLogRel = true
		}
	}
	if !foundReleaseRel || !foundWorkLogRel {
		t.Fatalf("knowledge targets = %#v, want release %q and work log %q", relationships, releaseMainTargetID, workLogTargetID)
	}

	workLogs, err := target.store.ListWorkLogs(ctx, storage.WorkLogFilter{TaskID: taskTargetID})
	if err != nil {
		t.Fatalf("List imported work logs: %v", err)
	}
	if len(workLogs) != 1 {
		t.Fatalf("work log count = %d, want 1", len(workLogs))
	}
	if workLogs[0].AgentName != workLog.AgentName || workLogs[0].EventType != workLog.EventType || workLogs[0].Summary != workLog.Summary {
		t.Fatalf("work log fields not preserved: got %#v, want agent=%q event=%q summary=%q",
			workLogs[0], workLog.AgentName, workLog.EventType, workLog.Summary)
	}
	if !workLogs[0].CreatedAt.Equal(fixedPast) {
		t.Fatalf("work log CreatedAt = %s, want %s; CreatedAt re-stamped; must preserve wire value", workLogs[0].CreatedAt, fixedPast)
	}

	importedEscalation, err := testConcreteEscalationStore(t, target).GetEscalation(ctx, escTargetID)
	if err != nil {
		t.Fatalf("Get imported escalation: %v", err)
	}
	if importedEscalation.TaskID != taskTargetID || importedEscalation.Question != esc.Question {
		t.Fatalf("escalation mismatch: got task=%q question=%q, want %q/%q",
			importedEscalation.TaskID, importedEscalation.Question, taskTargetID, esc.Question)
	}
	if importedEscalation.ResolvedAt == nil || !importedEscalation.ResolvedAt.Equal(*resolvedEsc.ResolvedAt) {
		t.Fatalf("escalation ResolvedAt = %v, want preserved original %v", importedEscalation.ResolvedAt, resolvedEsc.ResolvedAt)
	}
	if importedEscalation.Answer != resolvedEsc.Answer || importedEscalation.ResolvedBy != resolvedEsc.ResolvedBy {
		t.Fatalf("escalation resolution not preserved: answer=%q resolved_by=%q, want %q/%q",
			importedEscalation.Answer, importedEscalation.ResolvedBy, resolvedEsc.Answer, resolvedEsc.ResolvedBy)
	}
	if !importedEscalation.CreatedAt.Equal(resolvedEsc.CreatedAt) {
		t.Fatalf("escalation CreatedAt = %s, want preserved original %s",
			importedEscalation.CreatedAt.Format(time.RFC3339Nano), resolvedEsc.CreatedAt.Format(time.RFC3339Nano))
	}

	taskDeps, err := target.services.entity.TaskDeps.ListDependencies(ctx, storage.TaskDependencyFilter{TaskID: taskTargetID})
	if err != nil {
		t.Fatalf("List imported task dependencies: %v", err)
	}
	if len(taskDeps) != 1 || taskDeps[0].DependsOnTaskID != blockerTaskTargetID {
		t.Fatalf("task dependencies = %#v, want dependency on %q", taskDeps, blockerTaskTargetID)
	}
	releaseDeps, err := target.services.entity.ReleaseDeps.ListDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: releaseMainTargetID})
	if err != nil {
		t.Fatalf("List imported release dependencies: %v", err)
	}
	if len(releaseDeps) != 1 || releaseDeps[0].DependsOnReleaseID != releasePrereqTargetID {
		t.Fatalf("release dependencies = %#v, want dependency on %q", releaseDeps, releasePrereqTargetID)
	}

	assertImportedStoreCounts(t, ctx, target, expectedCounts)

	// Integration: re-running the identical import into the same target is a no-op
	// (idempotent/resumable). This composes the transactional-idempotency guarantee
	// onto the FULL entity graph — not just a minimal fixture — proving a repeated
	// migrate cannot duplicate any write-surface entity.
	rerunResult, err := target.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import",
		"file":   output,
	}))
	if err != nil {
		t.Fatalf("re-run import: %v", err)
	}
	var rerun struct {
		Imported        int                       `json:"imported"`
		AlreadyImported bool                      `json:"already_imported"`
		SourceToTarget  syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(rerunResult, &rerun); err != nil {
		t.Fatalf("unmarshal re-run import result: %v", err)
	}
	if rerun.Imported != 0 {
		t.Fatalf("re-run imported = %d, want 0 (idempotent no-op)", rerun.Imported)
	}
	if !rerun.AlreadyImported {
		t.Fatal("re-run already_imported = false, want true")
	}
	if !reflect.DeepEqual(rerun.SourceToTarget, imported.SourceToTarget) {
		t.Fatalf("re-run source_to_target = %#v, want identical to first import %#v", rerun.SourceToTarget, imported.SourceToTarget)
	}
	// Store counts unchanged after the no-op re-run — zero duplicate rows.
	assertImportedStoreCounts(t, ctx, target, expectedCounts)
}

func TestInterchange_ResolvedEscalationRoundTripPreservesResolution(t *testing.T) {
	source := testPluginWithEscalationStore(t)
	target := testPluginWithEscalationStore(t)
	ctx := context.Background()

	project, err := source.services.entity.Projects.Create(ctx, model.CreateProject{
		Name:        "Escalation Fidelity Project",
		Description: "resolved escalation round trip",
		Priority:    "high",
		ProcessName: model.TaskProcessName,
	})
	if err != nil {
		t.Fatalf("Create project: %v", err)
	}

	// The task is just an escalation anchor. Created via the low-level store so
	// the project-only shape does not pull in a default Backlog epic+journey
	// (service create now attaches one), keeping this escalation-focused fixture
	// at exactly {project, task, escalation}.
	task, err := source.store.CreateTask(ctx, model.CreateTask{
		ProjectID:          project.ID,
		Title:              "Resolve portable escalation",
		Description:        "task carrying a resolved escalation",
		AcceptanceCriteria: "resolution survives export/import",
		Priority:           "critical",
		AssignedTo:         "agent-alpha",
		EstimatedHours:     1,
	})
	if err != nil {
		t.Fatalf("Create task: %v", err)
	}

	esc, err := testConcreteEscalationStore(t, source).CreateEscalation(ctx, &escalation.Escalation{
		TaskID:         task.ID,
		Question:       "Approve deployment?",
		Options:        []string{"approved-answer", "defer"},
		Metadata:       map[string]string{"severity": "high"},
		ExecutorName:   "codex",
		ContextSummary: "deployment approval needed",
		WorktreePath:   "/tmp/source-worktree",
	})
	if err != nil {
		t.Fatalf("Create escalation: %v", err)
	}
	if _, err := source.escStore.ResolveEscalation(ctx, esc.ID, "approved-answer", "operator-jane"); err != nil {
		t.Fatalf("Resolve escalation: %v", err)
	}
	resolved, err := testConcreteEscalationStore(t, source).GetEscalation(ctx, esc.ID)
	if err != nil {
		t.Fatalf("Get resolved escalation: %v", err)
	}
	if resolved.ResolvedAt == nil {
		t.Fatal("resolved escalation has nil ResolvedAt")
	}

	output := filepath.Join(t.TempDir(), "resolved-escalation-export.json")
	exportResult, err := source.HandleRequest(ctx, "export", mustMarshal(t, map[string]any{
		"action": "export",
		"output": output,
	}))
	if err != nil {
		t.Fatalf("export: %v", err)
	}
	var exported struct {
		Exported int            `json:"exported"`
		Path     string         `json:"path"`
		Counts   map[string]int `json:"counts"`
	}
	if err := json.Unmarshal(exportResult, &exported); err != nil {
		t.Fatalf("unmarshal export result: %v", err)
	}
	expectedCounts := map[string]int{
		"projects":    1,
		"tasks":       1,
		"escalations": 1,
	}
	if exported.Counts["escalations"] != 1 {
		t.Fatalf("exported escalations = %d, want 1 (all counts: %#v)", exported.Counts["escalations"], exported.Counts)
	}
	if exported.Exported != totalTestInterchangeCount(expectedCounts) {
		t.Fatalf("exported = %d, want %d", exported.Exported, totalTestInterchangeCount(expectedCounts))
	}
	assertInterchangeCounts(t, exported.Counts, expectedCounts)

	importResult, err := target.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import",
		"file":   output,
	}))
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	var imported struct {
		Imported       int                       `json:"imported"`
		SourceToTarget syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(importResult, &imported); err != nil {
		t.Fatalf("unmarshal import result: %v", err)
	}
	if imported.Imported != totalTestInterchangeCount(expectedCounts) {
		t.Fatalf("imported = %d, want %d", imported.Imported, totalTestInterchangeCount(expectedCounts))
	}

	taskTargetID := requireTargetID(t, imported.SourceToTarget, task.ID)
	escTargetID := requireTargetID(t, imported.SourceToTarget, esc.ID)
	if escTargetID != esc.ID {
		t.Fatalf("target escalation id = %q, want preserved source id %q", escTargetID, esc.ID)
	}
	importedEscalation, err := testConcreteEscalationStore(t, target).GetEscalation(ctx, escTargetID)
	if err != nil {
		t.Fatalf("Get imported escalation: %v", err)
	}
	if importedEscalation.ResolvedAt == nil {
		t.Fatal("imported escalation ResolvedAt is nil")
	}
	if !importedEscalation.ResolvedAt.Equal(*resolved.ResolvedAt) {
		t.Fatalf("resolved_at = %s, want %s", importedEscalation.ResolvedAt.Format(time.RFC3339Nano), resolved.ResolvedAt.Format(time.RFC3339Nano))
	}
	if !importedEscalation.CreatedAt.Equal(resolved.CreatedAt) {
		t.Fatalf("created_at = %s, want %s", importedEscalation.CreatedAt.Format(time.RFC3339Nano), resolved.CreatedAt.Format(time.RFC3339Nano))
	}
	if importedEscalation.Answer != "approved-answer" {
		t.Fatalf("answer = %q, want approved-answer", importedEscalation.Answer)
	}
	if importedEscalation.ResolvedBy != "operator-jane" {
		t.Fatalf("resolved_by = %q, want operator-jane", importedEscalation.ResolvedBy)
	}
	if importedEscalation.TaskID != taskTargetID {
		t.Fatalf("task_id = %q, want remapped task id %q", importedEscalation.TaskID, taskTargetID)
	}
	if importedEscalation.Question != resolved.Question ||
		importedEscalation.ExecutorName != resolved.ExecutorName ||
		importedEscalation.ContextSummary != resolved.ContextSummary ||
		importedEscalation.WorktreePath != resolved.WorktreePath {
		t.Fatalf("imported escalation fields = question:%q executor:%q context:%q worktree:%q, want %q/%q/%q/%q",
			importedEscalation.Question, importedEscalation.ExecutorName, importedEscalation.ContextSummary, importedEscalation.WorktreePath,
			resolved.Question, resolved.ExecutorName, resolved.ContextSummary, resolved.WorktreePath)
	}
}

func TestInterchangeImportRejectsMalformedAndWrongVersionFiles(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()

	tests := []struct {
		name    string
		content string
	}{
		{name: "malformed", content: `{"version":`},
		{name: "wrong_version", content: `{"version":"weft.interchange/v0"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "input.json")
			if err := os.WriteFile(path, []byte(tt.content), 0o644); err != nil {
				t.Fatalf("write input: %v", err)
			}
			_, err := p.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
				"action": "import",
				"file":   path,
			}))
			if err == nil {
				t.Fatal("expected import error")
			}
			var pe *ProtocolError
			if !errors.As(err, &pe) {
				t.Fatalf("expected ProtocolError, got %T: %v", err, err)
			}
			if pe.Code != "INVALID_PARAMS" {
				t.Fatalf("error code = %q, want INVALID_PARAMS", pe.Code)
			}
		})
	}
}

func testPluginWithEscalationStore(t *testing.T) *Plugin {
	t.Helper()
	p := testPlugin(t)
	escStore, err := escalation.NewStore(filepath.Join(t.TempDir(), "daemon.db"))
	if err != nil {
		t.Fatalf("creating escalation store: %v", err)
	}
	p.escStore = escStore
	t.Cleanup(func() { _ = escStore.Close() })
	return p
}

func validInterchangeDesignContent() string {
	return "<problem_analysis>problem</problem_analysis>" +
		"<proposed_solution>solution</proposed_solution>" +
		"<implementation_plan>plan</implementation_plan>" +
		"<technical_decisions>decisions</technical_decisions>" +
		"<testing_strategy>tests</testing_strategy>" +
		"<risk_assessment>risks</risk_assessment>"
}

func totalTestInterchangeCount(counts map[string]int) int {
	total := 0
	for _, count := range counts {
		total += count
	}
	return total
}

func assertInterchangeCounts(t *testing.T, got, want map[string]int) {
	t.Helper()
	for key, wantCount := range want {
		if got[key] != wantCount {
			t.Fatalf("count[%s] = %d, want %d (all counts: %#v)", key, got[key], wantCount, got)
		}
	}
}

func requireTargetID(t *testing.T, sourceMap syncinterchange.SourceMap, sourceID string) string {
	t.Helper()
	targetID := sourceMap[sourceID]
	if targetID == "" {
		t.Fatalf("missing source_to_target entry for %q", sourceID)
	}
	return targetID
}

// TestCheckInterchangeLimitBoundary pins the export ceiling semantics:
// interchangeRecordLimit is the maximum ALLOWED record count, so a count
// exactly at the limit is a complete, valid export and must pass. Only a
// count strictly greater than the limit (detectable because each export List
// fetches interchangeRecordLimit+1 as an overflow sentinel) is rejected.
func TestCheckInterchangeLimitBoundary(t *testing.T) {
	cases := []struct {
		name      string
		count     int
		wantError bool
	}{
		{name: "below limit", count: interchangeRecordLimit - 1, wantError: false},
		{name: "exactly at limit", count: interchangeRecordLimit, wantError: false},
		{name: "one over limit (sentinel)", count: interchangeRecordLimit + 1, wantError: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := checkInterchangeLimit("tasks", tc.count)
			if tc.wantError && err == nil {
				t.Fatalf("count %d: expected limit error, got nil", tc.count)
			}
			if !tc.wantError && err != nil {
				t.Fatalf("count %d: expected no error, got %v", tc.count, err)
			}
		})
	}
}

func assertImportedStoreCounts(t *testing.T, ctx context.Context, p *Plugin, want map[string]int) {
	t.Helper()
	projects, err := p.services.entity.Projects.List(ctx, storage.ProjectFilter{Status: "active"})
	if err != nil {
		t.Fatalf("List projects: %v", err)
	}
	releases, err := p.services.entity.Releases.List(ctx, storage.ReleaseFilter{IncludeArchived: true})
	if err != nil {
		t.Fatalf("List releases: %v", err)
	}
	epics, err := p.services.entity.Epics.List(ctx, storage.EpicFilter{})
	if err != nil {
		t.Fatalf("List epics: %v", err)
	}
	journeys, err := p.services.entity.Journeys.List(ctx, storage.JourneyFilter{})
	if err != nil {
		t.Fatalf("List journeys: %v", err)
	}
	tasks, err := p.services.entity.Tasks.List(ctx, storage.TaskFilter{})
	if err != nil {
		t.Fatalf("List tasks: %v", err)
	}
	designs, err := p.services.workflow.Designs.List(ctx, storage.DesignFilter{})
	if err != nil {
		t.Fatalf("List designs: %v", err)
	}
	decisions, err := p.services.knowledge.Decisions.List(ctx, storage.DecisionFilter{})
	if err != nil {
		t.Fatalf("List decisions: %v", err)
	}
	knowledge, err := p.store.ListRelationships(ctx, storage.KnowledgeRelFilter{})
	if err != nil {
		t.Fatalf("List knowledge relationships: %v", err)
	}
	workLogs, err := p.store.ListWorkLogs(ctx, storage.WorkLogFilter{})
	if err != nil {
		t.Fatalf("List work logs: %v", err)
	}
	escalations, err := testConcreteEscalationStore(t, p).ListAllEscalations(ctx)
	if err != nil {
		t.Fatalf("List escalations: %v", err)
	}
	taskDeps, err := p.services.entity.TaskDeps.ListDependencies(ctx, storage.TaskDependencyFilter{})
	if err != nil {
		t.Fatalf("List task dependencies: %v", err)
	}
	releaseDeps, err := p.services.entity.ReleaseDeps.ListDependencies(ctx, storage.ReleaseDependencyFilter{})
	if err != nil {
		t.Fatalf("List release dependencies: %v", err)
	}

	got := map[string]int{
		"projects":             len(projects),
		"releases":             len(releases),
		"epics":                len(epics),
		"journeys":             len(journeys),
		"tasks":                len(tasks),
		"designs":              len(designs),
		"decisions":            len(decisions),
		"knowledge":            len(knowledge),
		"work_logs":            len(workLogs),
		"escalations":          len(escalations),
		"task_dependencies":    len(taskDeps),
		"release_dependencies": len(releaseDeps),
	}
	assertInterchangeCounts(t, got, want)
}

func testConcreteEscalationStore(t *testing.T, p *Plugin) *escalation.Store {
	t.Helper()
	store, ok := p.escStore.(*escalation.Store)
	if !ok {
		t.Fatalf("fixture requires concrete escalation store, got %T", p.escStore)
	}
	return store
}

func TestInterchangeRoundTripTaskWSJF(t *testing.T) {
	source, target := testPlugin(t), testPlugin(t)
	ctx := t.Context()
	project := liveID(t, liveCall(t, source, "projects", map[string]any{"action": "create", "name": "Portable"}))
	two, three, four, eight := 2, 3, 4, 8
	task, err := source.services.entity.Tasks.Create(ctx, model.CreateTask{ProjectID: project, Title: "Scored"},
		service.WithTaskWSJF(service.TaskWSJFEdit{UserValue: &two, TimeCriticality: &three, RiskReduction: &four, JobSize: &eight, AgentID: "planner"}))
	if err != nil {
		t.Fatal(err)
	}
	unscored := liveID(t, liveCall(t, source, "tasks", map[string]any{"action": "create", "project_id": project, "name": "Unscored"}))
	file := filepath.Join(t.TempDir(), "scores.json")
	liveCall(t, source, "export", map[string]any{"action": "export", "output": file})
	onDisk, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(onDisk, []byte(`"wsjf":`)) {
		t.Fatalf("derived value in the export: %s", onDisk)
	}
	args := map[string]any{"action": "import", "file": file}
	raw := liveCall(t, target, "import", args)
	var imported struct {
		SourceToTarget syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(raw, &imported); err != nil {
		t.Fatal(err)
	}
	got, err := target.services.entity.Tasks.Get(ctx, requireTargetID(t, imported.SourceToTarget, task.ID))
	if err != nil || got.WSJF != "1.13" || !reflect.DeepEqual(got.TaskWSJF, task.TaskWSJF) {
		t.Fatalf("score didn't round-trip: got=%+v want=%+v error=%v", got, task.TaskWSJF, err)
	}
	got, err = target.services.entity.Tasks.Get(ctx, requireTargetID(t, imported.SourceToTarget, unscored))
	if err != nil || got.TaskWSJF != nil {
		t.Fatalf("unscored task changed: got=%+v err=%v", got, err)
	}
	retry := liveCall(t, target, "import", args)
	var retried struct {
		SourceToTarget syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(retry, &retried); err != nil || !reflect.DeepEqual(retried.SourceToTarget, imported.SourceToTarget) {
		t.Fatalf("retry identity changed: %s, err=%v", retry, err)
	}
	bad := bytes.Replace(onDisk, []byte(`"wsjf_job_size": 8`), []byte(`"wsjf_job_size": 11`), 1)
	if bytes.Equal(bad, onDisk) {
		t.Fatal("fixture lacks the portable job size")
	}
	badDir := t.TempDir()
	badRoot, err := os.OpenRoot(badDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = badRoot.Close() })
	const badFile = "invalid.json"
	if err := badRoot.WriteFile(badFile, bad, 0600); err != nil {
		t.Fatal(err)
	}
	args["file"] = filepath.Join(badDir, badFile)
	empty := testPlugin(t)
	if _, err := empty.HandleRequest(ctx, "import", mustMarshal(t, args)); err == nil {
		t.Fatal("import accepted an invalid portable scorecard")
	}
	projects, err := empty.services.entity.Projects.List(ctx, storage.ProjectFilter{})
	if err != nil || len(projects) != 0 {
		t.Fatalf("failed import published projects: %v, err=%v", projects, err)
	}
}
