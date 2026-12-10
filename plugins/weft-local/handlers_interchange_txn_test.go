package weftlocal

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/pkg/syncinterchange"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestImport_PartialFailure_RollsBack(t *testing.T) {
	p := testPluginWithEscalationStore(t)
	ctx := context.Background()

	env := importTxnFailureEnvelope(false)
	path := writeImportEnvelopeFileForTxnTest(t, env)

	_, err := p.handleImportInterchange(ctx, importInterchangeParams{File: path})
	requireRolledBackImportError(t, err, 2)

	assertImportedStoreCounts(t, ctx, p, zeroInterchangeCountsForTxnTest())

	digest, err := interchangeEnvelopeDigest(env)
	if err != nil {
		t.Fatalf("interchangeEnvelopeDigest: %v", err)
	}
	ledger := p.store.(storage.InterchangeImportStore)
	entry, err := ledger.GetInterchangeImport(ctx, digest)
	if err != nil {
		t.Fatalf("GetInterchangeImport: %v", err)
	}
	if entry != nil {
		t.Fatalf("ledger row persisted after rollback: %#v", entry)
	}
}

func TestImport_ReRun_IsNoOp(t *testing.T) {
	p := testPluginWithEscalationStore(t)
	ctx := context.Background()

	env := syncinterchange.NewEnvelope()
	env.Projects = append(env.Projects, syncinterchange.Project{
		SourceID:    "proj-1",
		Name:        "Idempotent Project",
		Description: "import once",
	})
	env.Tasks = append(env.Tasks, syncinterchange.Task{
		SourceID:        "task-1",
		ProjectSourceID: "proj-1",
		Title:           "Idempotent Task",
		Priority:        "high",
	})
	env.WorkLogs = append(env.WorkLogs, syncinterchange.WorkLog{
		SourceID:     "work-log-1",
		TaskSourceID: "task-1",
		AgentName:    "agent-idempotent",
		EventType:    "progress",
		Summary:      "first import",
	})
	env.Knowledge = append(env.Knowledge, syncinterchange.KnowledgeRelationship{
		SourceID:     "knowledge-1",
		FromSourceID: "task-1",
		FromType:     syncinterchange.EntityTask,
		ToSourceID:   "proj-1",
		ToType:       syncinterchange.EntityProject,
		RelationType: "related",
	})
	path := writeImportEnvelopeFileForTxnTest(t, env)

	firstRaw, err := p.handleImportInterchange(ctx, importInterchangeParams{File: path})
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	first := unmarshalImportTxnResult(t, firstRaw)
	if first.Imported != 4 {
		t.Fatalf("first imported = %d, want 4", first.Imported)
	}
	if first.AlreadyImported {
		t.Fatal("first already_imported = true, want false")
	}
	if len(first.SourceToTarget) != 4 {
		t.Fatalf("first source_to_target len = %d, want 4", len(first.SourceToTarget))
	}

	expectedCounts := zeroInterchangeCountsForTxnTest()
	expectedCounts["projects"] = 1
	expectedCounts["tasks"] = 1
	expectedCounts["work_logs"] = 1
	expectedCounts["knowledge"] = 1
	assertImportedStoreCounts(t, ctx, p, expectedCounts)

	secondRaw, err := p.handleImportInterchange(ctx, importInterchangeParams{File: path})
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	second := unmarshalImportTxnResult(t, secondRaw)
	if second.Imported != 0 {
		t.Fatalf("second imported = %d, want 0", second.Imported)
	}
	if !second.AlreadyImported {
		t.Fatal("second already_imported = false, want true")
	}
	if !reflect.DeepEqual(second.SourceToTarget, first.SourceToTarget) {
		t.Fatalf("second source_to_target = %#v, want %#v", second.SourceToTarget, first.SourceToTarget)
	}
	assertImportedStoreCounts(t, ctx, p, expectedCounts)
}

func TestImport_EscalationRollback_IsAtomic(t *testing.T) {
	p := testPluginWithEscalationStore(t)
	ctx := context.Background()

	env := importTxnFailureEnvelope(true)
	path := writeImportEnvelopeFileForTxnTest(t, env)

	_, err := p.handleImportInterchange(ctx, importInterchangeParams{File: path})
	requireRolledBackImportError(t, err, 3)

	assertImportedStoreCounts(t, ctx, p, zeroInterchangeCountsForTxnTest())
	if _, gErr := testConcreteEscalationStore(t, p).GetEscalation(ctx, "esc-rollback"); !errors.Is(gErr, escalation.ErrNotFound) {
		t.Fatalf("GetEscalation error = %v, want escalation.ErrNotFound", gErr)
	}
	all, err := testConcreteEscalationStore(t, p).ListAllEscalations(ctx)
	if err != nil {
		t.Fatalf("ListAllEscalations: %v", err)
	}
	if len(all) != 0 {
		t.Fatalf("all escalations = %#v, want empty after rollback", all)
	}
	pending, err := testConcreteEscalationStore(t, p).CountPendingEscalations(ctx)
	if err != nil {
		t.Fatalf("CountPendingEscalations: %v", err)
	}
	if pending != 0 {
		t.Fatalf("pending escalations = %d, want 0 after rollback", pending)
	}
}

func TestImport_Escalation_HappyPathCommits(t *testing.T) {
	p := testPluginWithEscalationStore(t)
	ctx := context.Background()
	createdAt := time.Date(2026, time.June, 17, 12, 30, 0, 0, time.UTC)

	env := syncinterchange.NewEnvelope()
	env.Projects = append(env.Projects, syncinterchange.Project{
		SourceID: "proj-esc-happy",
		Name:     "Escalation Import Project",
	})
	env.Tasks = append(env.Tasks, syncinterchange.Task{
		SourceID:        "task-esc-happy",
		ProjectSourceID: "proj-esc-happy",
		Title:           "Escalation Import Task",
		Priority:        "medium",
	})
	env.Escalations = append(env.Escalations, syncinterchange.Escalation{
		SourceID:       "esc-happy",
		TaskSourceID:   "task-esc-happy",
		Question:       "Proceed with import?",
		Options:        []string{"yes", "no"},
		Metadata:       map[string]string{"source": "test"},
		ExecutorName:   "agent-happy",
		ContextSummary: "happy path context",
		WorktreePath:   "/tmp/worktrees/esc-happy",
		CreatedAt:      createdAt,
	})
	env.Knowledge = append(env.Knowledge, syncinterchange.KnowledgeRelationship{
		SourceID:     "knowledge-esc-happy",
		FromSourceID: "task-esc-happy",
		FromType:     syncinterchange.EntityTask,
		ToSourceID:   "proj-esc-happy",
		ToType:       syncinterchange.EntityProject,
		RelationType: "related",
	})
	path := writeImportEnvelopeFileForTxnTest(t, env)

	firstRaw, err := p.handleImportInterchange(ctx, importInterchangeParams{File: path})
	if err != nil {
		t.Fatalf("first import: %v", err)
	}
	first := unmarshalImportTxnResult(t, firstRaw)
	if first.Imported != 4 {
		t.Fatalf("first imported = %d, want 4", first.Imported)
	}
	if first.Unsupported.Escalations != 0 {
		t.Fatalf("unsupported.escalations = %d, want 0 when an escalation store is present", first.Unsupported.Escalations)
	}
	if first.AlreadyImported {
		t.Fatal("first already_imported = true, want false")
	}

	got, err := testConcreteEscalationStore(t, p).GetEscalation(ctx, "esc-happy")
	if err != nil {
		t.Fatalf("GetEscalation: %v", err)
	}
	if got.ID != "esc-happy" || !got.CreatedAt.Equal(createdAt) {
		t.Fatalf("escalation = %#v, want preserved ID and CreatedAt", got)
	}
	if got.Metadata["source"] != "test" || got.ContextSummary != "happy path context" || got.WorktreePath != "/tmp/worktrees/esc-happy" {
		t.Fatalf("escalation fidelity mismatch: %#v", got)
	}

	secondRaw, err := p.handleImportInterchange(ctx, importInterchangeParams{File: path})
	if err != nil {
		t.Fatalf("second import: %v", err)
	}
	second := unmarshalImportTxnResult(t, secondRaw)
	if second.Imported != 0 {
		t.Fatalf("second imported = %d, want 0", second.Imported)
	}
	if !second.AlreadyImported {
		t.Fatal("second already_imported = false, want true")
	}
	all, err := testConcreteEscalationStore(t, p).ListAllEscalations(ctx)
	if err != nil {
		t.Fatalf("ListAllEscalations: %v", err)
	}
	if len(all) != 1 {
		t.Fatalf("ListAllEscalations len = %d, want 1 after re-run", len(all))
	}
}

func TestImport_NoEscalationStore_SkipsEscalations(t *testing.T) {
	p := testPlugin(t)
	ctx := context.Background()
	if p.escStore != nil {
		t.Fatal("testPlugin unexpectedly configured an escalation store")
	}

	env := syncinterchange.NewEnvelope()
	env.Projects = append(env.Projects, syncinterchange.Project{
		SourceID: "proj-no-esc-store",
		Name:     "No Escalation Store Project",
	})
	env.Tasks = append(env.Tasks, syncinterchange.Task{
		SourceID:        "task-no-esc-store",
		ProjectSourceID: "proj-no-esc-store",
		Title:           "No Escalation Store Task",
		Priority:        "medium",
	})
	env.Escalations = append(env.Escalations, syncinterchange.Escalation{
		SourceID:     "esc-no-store",
		TaskSourceID: "task-no-esc-store",
		Question:     "Skip without an escalation store?",
		Options:      []string{"yes", "no"},
		CreatedAt:    time.Date(2026, time.June, 17, 13, 0, 0, 0, time.UTC),
	})
	path := writeImportEnvelopeFileForTxnTest(t, env)

	raw, err := p.handleImportInterchange(ctx, importInterchangeParams{File: path})
	if err != nil {
		t.Fatalf("import without escalation store: %v", err)
	}
	result := unmarshalImportTxnResult(t, raw)
	if result.Imported != 2 {
		t.Fatalf("imported = %d, want 2 project/task records", result.Imported)
	}
	if result.AlreadyImported {
		t.Fatal("already_imported = true, want false")
	}
	if _, ok := result.SourceToTarget["esc-no-store"]; ok {
		t.Fatalf("source_to_target contains skipped escalation: %#v", result.SourceToTarget)
	}
	if result.Unsupported.Escalations != 1 {
		t.Fatalf("unsupported.escalations = %d, want 1 (the caller MUST see the dropped escalation, not only a log line)", result.Unsupported.Escalations)
	}

	projects, err := p.services.entity.Projects.List(ctx, storage.ProjectFilter{})
	if err != nil {
		t.Fatalf("List projects: %v", err)
	}
	if len(projects) != 1 || projects[0].Name != "No Escalation Store Project" {
		t.Fatalf("projects = %#v, want imported project", projects)
	}
	tasks, err := p.services.entity.Tasks.List(ctx, storage.TaskFilter{})
	if err != nil {
		t.Fatalf("List tasks: %v", err)
	}
	if len(tasks) != 1 || tasks[0].Title != "No Escalation Store Task" {
		t.Fatalf("tasks = %#v, want imported task", tasks)
	}
}

type importTxnResult struct {
	Imported        int                       `json:"imported"`
	AlreadyImported bool                      `json:"already_imported"`
	SourceToTarget  syncinterchange.SourceMap `json:"source_to_target"`
	Unsupported     importTxnUnsupported      `json:"unsupported"`
}

type importTxnUnsupported struct {
	Escalations int `json:"escalations"`
}

func unmarshalImportTxnResult(t *testing.T, res HandlerResult) importTxnResult {
	t.Helper()
	raw, err := res.encode(res.value)
	if err != nil {
		t.Fatalf("encode import result: %v", err)
	}
	var result importTxnResult
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatalf("unmarshal import result: %v", err)
	}
	return result
}

func importTxnFailureEnvelope(includeEscalation bool) syncinterchange.Envelope {
	env := syncinterchange.NewEnvelope()
	env.Projects = append(env.Projects, syncinterchange.Project{
		SourceID: "proj-rollback",
		Name:     "Rollback Project",
	})
	env.Tasks = append(env.Tasks, syncinterchange.Task{
		SourceID:        "task-rollback",
		ProjectSourceID: "proj-rollback",
		Title:           "Rollback Task",
		Priority:        "medium",
	})
	if includeEscalation {
		env.Escalations = append(env.Escalations, syncinterchange.Escalation{
			SourceID:     "esc-rollback",
			TaskSourceID: "task-rollback",
			Question:     "Rollback escalation?",
			Options:      []string{"yes", "no"},
			CreatedAt:    time.Date(2026, 6, 16, 12, 0, 0, 0, time.UTC),
		})
	}
	env.Knowledge = append(env.Knowledge, syncinterchange.KnowledgeRelationship{
		SourceID:     "knowledge-dangling",
		FromSourceID: "task-rollback",
		FromType:     syncinterchange.EntityTask,
		ToSourceID:   "task-missing",
		ToType:       syncinterchange.EntityTask,
		RelationType: "related",
	})
	return env
}

func writeImportEnvelopeFileForTxnTest(t *testing.T, env syncinterchange.Envelope) string {
	t.Helper()
	data, err := syncinterchange.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	path := filepath.Join(t.TempDir(), "interchange.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write interchange file: %v", err)
	}
	return path
}

func requireRolledBackImportError(t *testing.T, err error, wantProcessed int) {
	t.Helper()
	if err == nil {
		t.Fatal("expected import error")
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) {
		t.Fatalf("expected *ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "INVALID_PARAMS" {
		t.Fatalf("Code = %q, want INVALID_PARAMS", pe.Code)
	}
	wantMessagePart := "processed "
	if !strings.Contains(pe.Message, wantMessagePart) || !strings.Contains(pe.Message, "(rolled back)") {
		t.Fatalf("message does not report rolled-back processing: %q", pe.Message)
	}
	if got, ok := pe.Details["imported"]; !ok || got != wantProcessed {
		t.Fatalf("Details[imported] = %v (ok=%v), want %d", got, ok, wantProcessed)
	}
	if got, ok := pe.Details["rolled_back"]; !ok || got != true {
		t.Fatalf("Details[rolled_back] = %v (ok=%v), want true", got, ok)
	}
}

func zeroInterchangeCountsForTxnTest() map[string]int {
	return map[string]int{
		"projects":             0,
		"releases":             0,
		"epics":                0,
		"journeys":             0,
		"tasks":                0,
		"designs":              0,
		"decisions":            0,
		"knowledge":            0,
		"work_logs":            0,
		"escalations":          0,
		"task_dependencies":    0,
		"release_dependencies": 0,
	}
}
