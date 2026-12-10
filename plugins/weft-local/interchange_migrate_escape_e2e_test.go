package weftlocal

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// This file holds the weft-local (local) half of the cross-plugin
// interchange integration proof.
//
// The cross-plugin boundary is the frozen syncinterchange.Envelope JSON file,
// vendored by the local plugin and any external storage plugin. An external
// storage plugin cannot import weft-local in-process, so the full round-trip is
// proved as two real-code halves sharing that one frozen wire:
//
//   - MIGRATE producer (HERE): the REAL weft-local export emits a full-graph
//     envelope that INCLUDES the three entity kinds a cloud store cannot write
//     (work_log, generic non-decision knowledge, journey-less task). This pins
//     that migrate actually carries those entities to the boundary, so the
//     consumer's "unsupported" accounting is asserting against the real wire and
//     nothing is dropped on the LOCAL side before it leaves.
//   - MIGRATE consumer: the external store's import (real import; completeness +
//     fresh remote IDs + unsupported set).
//   - ESCAPE producer: the external store's export (real export; self-consistent
//     re-importable wire).
//   - ESCAPE consumer (HERE): the REAL weft-local import consumes a cloud-shaped
//     envelope (remote IDs as SourceIDs) into a fresh real local store, minting
//     fresh LOCAL IDs and remapping every relationship.

// TestMigrateLocalExportEmitsCloudUnsupportedEntities is the MIGRATE producer
// half. It populates a real local store with a full graph that includes the
// cloud-unsupported kinds, runs the REAL `weft export`, and asserts the emitted
// envelope carries every entity type — proving the local side of migrate emits
// exactly the wire the cloud import test consumes, and that the three
// cloud-unsupported entities (work_log, generic knowledge, journey-less task)
// are present in the wire (so the cloud's "unsupported" report reflects a real
// boundary, not a local omission).
func TestMigrateLocalExportEmitsCloudUnsupportedEntities(t *testing.T) {
	source := testPluginWithEscalationStore(t)
	ctx := context.Background()

	project, err := source.services.entity.Projects.Create(ctx, model.CreateProject{
		Name: "Migrate Project", Priority: "high", ProcessName: model.TaskProcessName,
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	relPrereq, err := source.services.entity.Releases.Create(ctx, model.CreateRelease{
		ProjectID: project.ID, Name: "Prereq Release", Status: string(model.ReleaseStatusPlanned), Labels: []string{"kind:prereq"},
	})
	if err != nil {
		t.Fatalf("create prereq release: %v", err)
	}
	relMain, err := source.services.entity.Releases.Create(ctx, model.CreateRelease{
		ProjectID: project.ID, Name: "Main Release", Status: string(model.ReleaseStatusInProgress), Labels: []string{"kind:main"},
	})
	if err != nil {
		t.Fatalf("create main release: %v", err)
	}
	epic, err := source.services.entity.Epics.Create(ctx, model.CreateEpic{
		ProjectID: project.ID, Name: "Epic", Status: "active", Priority: 7,
	})
	if err != nil {
		t.Fatalf("create epic: %v", err)
	}
	journey, err := source.services.entity.Journeys.Create(ctx, model.CreateJourney{
		EpicID: epic.ID, Name: "Journey", Status: "active", Priority: 8,
	})
	if err != nil {
		t.Fatalf("create journey: %v", err)
	}

	blocker, err := source.services.entity.Tasks.Create(ctx, model.CreateTask{
		ProjectID: project.ID, EpicID: epic.ID, JourneyID: journey.ID, ReleaseID: relPrereq.ID,
		Title: "Prerequisite task", Priority: "medium", AssignedTo: "agent-beta",
	})
	if err != nil {
		t.Fatalf("create blocker task: %v", err)
	}
	mainTask, err := source.services.entity.Tasks.Create(ctx, model.CreateTask{
		ProjectID: project.ID, EpicID: epic.ID, JourneyID: journey.ID, ReleaseID: relMain.ID,
		Title: "Primary task", Priority: "critical", AssignedTo: "agent-alpha",
	}, releaseAdditionFixtureApproval())
	if err != nil {
		t.Fatalf("create primary task: %v", err)
	}
	// A JOURNEY-LESS task (no EpicID/JourneyID): project-scoped only. The cloud
	// cannot store this (import-sd-4); migrate must still carry it across. Created
	// via the low-level store to reproduce legacy journey-less data: the service
	// create path now attaches a default Backlog journey, so it no longer yields
	// a journey-less task.
	freeTask, err := source.store.CreateTask(ctx, model.CreateTask{
		ProjectID: project.ID, Title: "Project-scoped task", Priority: "low",
	})
	if err != nil {
		t.Fatalf("create journey-less task: %v", err)
	}

	design, err := source.services.workflow.Designs.Create(ctx, model.CreateDesign{
		TaskID: mainTask.ID, Content: validInterchangeDesignContent(),
	})
	if err != nil {
		t.Fatalf("create design: %v", err)
	}
	if _, err := source.services.knowledge.Decisions.Create(ctx, model.CreateDecision{
		ProjectID: project.ID, Title: "Use interchange", DecisionType: model.DecisionTypeTechnical,
		Rationale: "movable stores", DecidedBy: model.DecidedByAgent,
	}); err != nil {
		t.Fatalf("create decision: %v", err)
	}

	workLog, err := source.store.CreateWorkLog(ctx, model.CreateWorkLog{
		TaskID: mainTask.ID, AgentName: "agent-alpha", EventType: model.WorkLogEventProgress, Summary: "made progress",
	})
	if err != nil {
		t.Fatalf("create work log: %v", err)
	}
	// A GENERIC (task<->work_log) knowledge edge: not decision<->decision, so the
	// cloud cannot write it (import-mf-3). Migrate must still carry it.
	if _, err := source.services.knowledge.Knowledge.Relate(ctx, model.CreateRelationship{
		SourceID: mainTask.ID, SourceType: string(syncinterchange.EntityTask),
		TargetID: workLog.ID, TargetType: string(syncinterchange.EntityWorkLog),
		RelationType: model.RelationTypeRelated, Description: "task generated work log",
	}); err != nil {
		t.Fatalf("create generic knowledge rel: %v", err)
	}
	// A decision-less, cloud-writable decision<->decision-style edge is not
	// available here (only one decision), but we add a task<->release edge so the
	// generic-knowledge surface is exercised end to end.
	if _, err := source.services.knowledge.Knowledge.Relate(ctx, model.CreateRelationship{
		SourceID: mainTask.ID, SourceType: string(syncinterchange.EntityTask),
		TargetID: relMain.ID, TargetType: string(syncinterchange.EntityRelease),
		RelationType: model.RelationTypeRelated, Description: "task implements release",
	}); err != nil {
		t.Fatalf("create task->release knowledge rel: %v", err)
	}

	if _, err := testConcreteEscalationStore(t, source).CreateEscalation(ctx, &escalation.Escalation{
		TaskID: mainTask.ID, Question: "Choose deployment window", Options: []string{"now", "later"},
		ExecutorName: "codex", ContextSummary: "release decision needed",
	}); err != nil {
		t.Fatalf("create escalation: %v", err)
	}
	if _, err := source.services.entity.TaskDeps.AddDependency(ctx, model.CreateTaskDependency{
		TaskID: mainTask.ID, DependsOnTaskID: blocker.ID,
	}); err != nil {
		t.Fatalf("create task dep: %v", err)
	}
	if _, err := source.services.entity.ReleaseDeps.AddDependency(ctx, model.CreateReleaseDependency{
		ReleaseID: relMain.ID, DependsOnReleaseID: relPrereq.ID,
	}); err != nil {
		t.Fatalf("create release dep: %v", err)
	}

	// Run the REAL export and read the produced wire back off disk.
	output := filepath.Join(t.TempDir(), "migrate-export.json")
	if _, err := source.HandleRequest(ctx, "export", mustMarshal(t, map[string]any{
		"action": "export", "output": output,
	})); err != nil {
		t.Fatalf("export: %v", err)
	}
	env := readExportedEnvelope(t, output)

	// The exported wire carries every entity type, including the three the cloud
	// cannot write — so migrate genuinely delivers them to the boundary.
	wantCounts := map[string]int{
		"projects": 1, "releases": 2, "epics": 1, "journeys": 1,
		"tasks": 3, "designs": 1, "decisions": 1,
		"knowledge": 2, "work_logs": 1, "escalations": 1,
		"task_dependencies": 1, "release_dependencies": 1,
	}
	gotCounts := map[string]int{
		"projects": len(env.Projects), "releases": len(env.Releases), "epics": len(env.Epics),
		"journeys": len(env.Journeys), "tasks": len(env.Tasks), "designs": len(env.Designs),
		"decisions": len(env.Decisions), "knowledge": len(env.Knowledge), "work_logs": len(env.WorkLogs),
		"escalations": len(env.Escalations), "task_dependencies": len(env.TaskDependencies),
		"release_dependencies": len(env.ReleaseDependencies),
	}
	for key, want := range wantCounts {
		if gotCounts[key] != want {
			t.Fatalf("exported %s = %d, want %d (full graph: %#v)", key, gotCounts[key], want, gotCounts)
		}
	}

	// The journey-less task is present in the wire with no journey ref (cloud
	// will mark it unsupported; local must still export it).
	if !envHasJourneylessTask(env, freeTask.ID) {
		t.Fatalf("journey-less task %q missing from export or carried a journey ref", freeTask.ID)
	}
	// The work_log is present (cloud-unsupported but must be on the wire).
	if len(env.WorkLogs) != 1 || env.WorkLogs[0].SourceID != workLog.ID {
		t.Fatalf("work_log not exported: %#v", env.WorkLogs)
	}
	// At least one generic (non-decision) knowledge edge is present.
	if !envHasGenericKnowledge(env) {
		t.Fatalf("no generic (non-decision<->decision) knowledge edge on the wire: %#v", env.Knowledge)
	}
	// And the design we created is anchored on the main task in the wire.
	if len(env.Designs) != 1 || env.Designs[0].SourceID != design.ID || env.Designs[0].TaskSourceID != mainTask.ID {
		t.Fatalf("design not exported with correct task anchor: %#v", env.Designs)
	}
}

// TestEscapeInterchangeFromCloudShapedEnvelope is the ESCAPE consumer half. It
// builds a cloud-shaped envelope (remote IDs carried as SourceIDs, the exact
// shape an external store's real export emits), runs the REAL `weft import` into a
// fresh local store, and asserts the escape round-trips: fresh LOCAL IDs on the
// target and every relationship remapped to the minted local IDs.
func TestEscapeInterchangeFromCloudShapedEnvelope(t *testing.T) {
	target := testPluginWithEscalationStore(t)
	ctx := context.Background()

	// A cloud-shaped envelope: numeric cloud IDs as SourceIDs, parent refs by
	// cloud ID, covering the cloud-writable surface (decision<->decision
	// knowledge, journey-scoped tasks, both dependency-edge kinds).
	env := cloudShapedEnvelope()
	file := filepath.Join(t.TempDir(), "cloud-export.json")
	writeEnvelopeFile(t, file, env)

	importResult, err := target.HandleRequest(ctx, "import", mustMarshal(t, map[string]any{
		"action": "import", "file": file,
	}))
	if err != nil {
		t.Fatalf("escape import (real local handler) returned error: %v", err)
	}
	var imported struct {
		Imported       int                       `json:"imported"`
		SourceToTarget syncinterchange.SourceMap `json:"source_to_target"`
	}
	if err := json.Unmarshal(importResult, &imported); err != nil {
		t.Fatalf("decode import result: %v", err)
	}

	// Every cloud source id except the fidelity-preserved escalation id must map
	// to a FRESH, non-empty local id. The 14
	// records are: 3001 project; 3002/3003 releases; 3004 epic; 3005 journey;
	// 3006/3007 tasks; 3008 design; 3009 escalation; 3010/3011 decisions;
	// 3012 task-dep; 3013 release-dep; 3014 decision<->decision knowledge.
	allSourceIDs := []string{
		"3001", "3002", "3003", "3004", "3005", "3006", "3007",
		"3008", "3009", "3010", "3011", "3012", "3013", "3014",
	}
	for _, src := range allSourceIDs {
		target := imported.SourceToTarget[src]
		if target == "" {
			t.Fatalf("escape: source_to_target missing cloud id %q (entity not imported)", src)
		}
		if src == "3009" {
			if target != src {
				t.Fatalf("escape: source_to_target[%q] = %q, want preserved escalation id", src, target)
			}
			continue
		}
		if target == src {
			t.Fatalf("escape: source_to_target[%q] reused the cloud id; local import must mint a fresh local id", src)
		}
	}
	if imported.Imported != len(allSourceIDs) {
		t.Fatalf("escape imported = %d, want %d", imported.Imported, len(allSourceIDs))
	}

	// Relationships remapped to fresh local IDs.
	projectTarget := imported.SourceToTarget["3001"]
	relMainTarget := imported.SourceToTarget["3003"]
	epicTarget := imported.SourceToTarget["3004"]
	journeyTarget := imported.SourceToTarget["3005"]
	taskTarget := imported.SourceToTarget["3006"]
	blockerTarget := imported.SourceToTarget["3007"]
	relPrereqTarget := imported.SourceToTarget["3002"]

	importedRelease, err := target.services.entity.Releases.Get(ctx, relMainTarget)
	if err != nil {
		t.Fatalf("get imported main release: %v", err)
	}
	if importedRelease.ProjectID != projectTarget {
		t.Fatalf("escape release project_id = %q, want remapped %q", importedRelease.ProjectID, projectTarget)
	}
	importedTask, err := target.services.entity.Tasks.Get(ctx, taskTarget)
	if err != nil {
		t.Fatalf("get imported task: %v", err)
	}
	if importedTask.ProjectID != projectTarget || importedTask.EpicID != epicTarget ||
		importedTask.JourneyID != journeyTarget || importedTask.ReleaseID != relMainTarget {
		t.Fatalf("escape task refs = project:%q epic:%q journey:%q release:%q, want %q/%q/%q/%q",
			importedTask.ProjectID, importedTask.EpicID, importedTask.JourneyID, importedTask.ReleaseID,
			projectTarget, epicTarget, journeyTarget, relMainTarget)
	}

	taskDeps, err := target.services.entity.TaskDeps.ListDependencies(ctx, storage.TaskDependencyFilter{TaskID: taskTarget})
	if err != nil {
		t.Fatalf("list imported task deps: %v", err)
	}
	if len(taskDeps) != 1 || taskDeps[0].DependsOnTaskID != blockerTarget {
		t.Fatalf("escape task deps = %#v, want dependency on %q", taskDeps, blockerTarget)
	}
	releaseDeps, err := target.services.entity.ReleaseDeps.ListDependencies(ctx, storage.ReleaseDependencyFilter{ReleaseID: relMainTarget})
	if err != nil {
		t.Fatalf("list imported release deps: %v", err)
	}
	if len(releaseDeps) != 1 || releaseDeps[0].DependsOnReleaseID != relPrereqTarget {
		t.Fatalf("escape release deps = %#v, want dependency on %q", releaseDeps, relPrereqTarget)
	}

	// Escalation imported and re-anchored on the imported (fresh-id) task.
	escTarget := imported.SourceToTarget["3009"]
	importedEsc, err := testConcreteEscalationStore(t, target).GetEscalation(ctx, escTarget)
	if err != nil {
		t.Fatalf("get imported escalation: %v", err)
	}
	if importedEsc.TaskID != taskTarget {
		t.Fatalf("escape escalation task_id = %q, want remapped %q", importedEsc.TaskID, taskTarget)
	}

	// decision<->decision knowledge edge remapped onto the imported decisions.
	dec1Target := imported.SourceToTarget["3010"]
	dec2Target := imported.SourceToTarget["3011"]
	importedSuperseded, err := target.services.knowledge.Decisions.Get(ctx, dec2Target)
	if err != nil {
		t.Fatalf("get imported superseded decision: %v", err)
	}
	if importedSuperseded.Status != model.DecisionStatusSuperseded {
		t.Fatalf("escape decision status = %q, want %q", importedSuperseded.Status, model.DecisionStatusSuperseded)
	}
	if importedSuperseded.SupersededBy != dec1Target {
		t.Fatalf("escape decision superseded_by = %q, want remapped %q", importedSuperseded.SupersededBy, dec1Target)
	}
	rels, err := target.store.ListRelationships(ctx, storage.KnowledgeRelFilter{SourceID: dec1Target})
	if err != nil {
		t.Fatalf("list imported knowledge rels: %v", err)
	}
	if len(rels) != 1 || rels[0].TargetID != dec2Target {
		t.Fatalf("escape knowledge edge = %#v, want dec1(%q)->dec2(%q)", rels, dec1Target, dec2Target)
	}

	// Round-trip count equivalence against the imported store.
	assertImportedStoreCounts(t, ctx, target, map[string]int{
		"projects": 1, "releases": 2, "epics": 1, "journeys": 1,
		"tasks": 2, "designs": 1, "decisions": 2,
		"knowledge": 1, "work_logs": 0, "escalations": 1,
		"task_dependencies": 1, "release_dependencies": 1,
	})
}

// cloudShapedEnvelope mirrors the wire an external store's real export emits:
// numeric remote IDs as SourceIDs, the cloud-writable surface only (every task is
// journey-scoped; the single knowledge edge is decision<->decision; no
// work_logs, since cloud export never emits them). Local import must mint fresh
// local IDs and remap every reference.
func cloudShapedEnvelope() syncinterchange.Envelope {
	return syncinterchange.Envelope{
		Version:  syncinterchange.Version,
		Projects: []syncinterchange.Project{{SourceID: "3001", Name: "Cloud Project", ProcessName: model.TaskProcessName}},
		Releases: []syncinterchange.Release{
			{SourceID: "3002", ProjectSourceID: "3001", Name: "Prereq Release", Status: string(model.ReleaseStatusPlanned)},
			{SourceID: "3003", ProjectSourceID: "3001", Name: "Main Release", Status: string(model.ReleaseStatusInProgress)},
		},
		Epics:    []syncinterchange.Epic{{SourceID: "3004", ProjectSourceID: "3001", Name: "Cloud Epic", Status: "active", Priority: 3}},
		Journeys: []syncinterchange.Journey{{SourceID: "3005", EpicSourceID: "3004", Name: "Cloud Journey", Status: "active", Priority: 4}},
		Tasks: []syncinterchange.Task{
			{SourceID: "3006", ProjectSourceID: "3001", EpicSourceID: "3004", JourneySourceID: "3005", ReleaseSourceID: "3003", Title: "Cloud Primary task", Priority: "high"},
			{SourceID: "3007", ProjectSourceID: "3001", EpicSourceID: "3004", JourneySourceID: "3005", ReleaseSourceID: "3002", Title: "Cloud Blocker task", Priority: "medium"},
		},
		Designs: []syncinterchange.Design{{SourceID: "3008", TaskSourceID: "3006", Content: validInterchangeDesignContent(), Status: "approved"}},
		Decisions: []syncinterchange.Decision{
			{SourceID: "3010", ProjectSourceID: "3001", Title: "Cloud Dec1", DecisionType: model.DecisionTypeTechnical},
			{SourceID: "3011", ProjectSourceID: "3001", Title: "Cloud Dec2", DecisionType: model.DecisionTypeTechnical, Status: model.DecisionStatusSuperseded, SupersededBy: "3010"},
		},
		Escalations: []syncinterchange.Escalation{{
			SourceID:     "3009",
			TaskSourceID: "3006",
			Question:     "Cloud escalation",
			CreatedAt:    time.Date(2026, 6, 16, 12, 0, 0, 0, time.UTC),
		}},
		TaskDependencies: []syncinterchange.TaskDependency{
			{SourceID: "3012", TaskSourceID: "3006", DependsOnTaskSourceID: "3007"},
		},
		ReleaseDependencies: []syncinterchange.ReleaseDependency{
			{SourceID: "3013", ReleaseSourceID: "3003", DependsOnReleaseSourceID: "3002"},
		},
		Knowledge: []syncinterchange.KnowledgeRelationship{
			{SourceID: "3014", FromSourceID: "3010", FromType: syncinterchange.EntityDecision, ToSourceID: "3011", ToType: syncinterchange.EntityDecision, RelationType: "supersedes"},
		},
	}
}

// TestMigrate_ProjectOnlyCreate_CarriesDefaultJourney is the acceptance proof
// for the default-Backlog behavior: a task created the natural project-only way
// (the real `weft tasks create` service path, no journey supplied) now exports
// WITH a journey reference, so it migrates cleanly to the cloud instead of being
// silently dropped as journey-less. This is the exact field that was absent in
// the bug repro.
func TestMigrate_ProjectOnlyCreate_CarriesDefaultJourney(t *testing.T) {
	source := testPluginWithEscalationStore(t)
	ctx := context.Background()

	project, err := source.services.entity.Projects.Create(ctx, model.CreateProject{
		Name: "Project-only migrate", Priority: "high", ProcessName: model.TaskProcessName,
	})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	// The natural path: project id + title, no journey. Before the fix this
	// produced a journey-less task that vanished on migrate.
	task, err := source.services.entity.Tasks.Create(ctx, model.CreateTask{
		ProjectID: project.ID, Title: "Filed without a journey", Priority: "low",
	})
	if err != nil {
		t.Fatalf("create project-only task: %v", err)
	}

	output := filepath.Join(t.TempDir(), "project-only-export.json")
	if _, err := source.HandleRequest(ctx, "export", mustMarshal(t, map[string]any{
		"action": "export", "output": output,
	})); err != nil {
		t.Fatalf("export: %v", err)
	}
	env := readExportedEnvelope(t, output)

	var found bool
	for _, tk := range env.Tasks {
		if tk.SourceID == task.ID {
			found = true
			if tk.JourneySourceID == "" {
				t.Fatalf("project-only task exported journey-less (the bug): %#v", tk)
			}
			if tk.EpicSourceID == "" {
				t.Errorf("project-only task exported without an epic ref: %#v", tk)
			}
		}
	}
	if !found {
		t.Fatalf("task %q missing from export", task.ID)
	}
	// The default Backlog journey it was attached to is on the wire too, so the
	// cloud import can resolve the task's journey ref.
	if len(env.Journeys) != 1 || env.Journeys[0].Name != storage.DefaultBacklogName {
		t.Fatalf("expected exactly one default Backlog journey on the wire, got %#v", env.Journeys)
	}
}

func envHasJourneylessTask(env syncinterchange.Envelope, sourceID string) bool {
	for _, tk := range env.Tasks {
		if tk.SourceID == sourceID {
			return tk.JourneySourceID == ""
		}
	}
	return false
}

func envHasGenericKnowledge(env syncinterchange.Envelope) bool {
	for _, k := range env.Knowledge {
		if k.FromType != syncinterchange.EntityDecision || k.ToType != syncinterchange.EntityDecision {
			return true
		}
	}
	return false
}

// readExportedEnvelope reads the file the real `weft export` wrote and decodes
// it through the frozen interchange format — the same path the cross-repo
// consumer uses.
func readExportedEnvelope(t *testing.T, path string) syncinterchange.Envelope {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read exported envelope %q: %v", path, err)
	}
	env, err := syncinterchange.Unmarshal(data)
	if err != nil {
		t.Fatalf("unmarshal exported envelope: %v", err)
	}
	if err := env.Validate(); err != nil {
		t.Fatalf("exported envelope invalid: %v", err)
	}
	return env
}

// writeEnvelopeFile marshals a (cloud-shaped) envelope to disk so the real
// `weft import` consumes it exactly as it would a cross-repo cloud export.
func writeEnvelopeFile(t *testing.T, path string, env syncinterchange.Envelope) {
	t.Helper()
	data, err := syncinterchange.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write envelope file: %v", err)
	}
}
