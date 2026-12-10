package enqueue_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/plugins/weft-local/enqueue"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// newTestDB opens a fresh SQLite database backed by a temp file so the
// task_queue schema is populated by sqlite.New (the canonical schema
// owner). Returning the *SQLiteStore lets the test query the row back.
func newTestDB(t *testing.T) *sqlite.SQLiteStore {
	t.Helper()
	tmpDir := t.TempDir()
	store, err := sqlite.New(filepath.Join(tmpDir, "test.db"), tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

// TestSQLiteEnqueuer_RoundTripPersistsRow exercises the migration AC:
// a LocalQueueSpec submitted through the neutral mcp.LocalQueueEnqueuer
// interface must produce a task_queue row indistinguishable from the
// legacy isqlite.SQLiteTaskLeaser.Enqueue path. Asserts every column the
// daemon worker depends on (status, project_root, payload JSON shape,
// required_engine, contract, workflow).
func TestSQLiteEnqueuer_RoundTripPersistsRow(t *testing.T) {
	store := newTestDB(t)
	enq := enqueue.NewSQLiteEnqueuer(store.DB())
	ctx := context.Background()

	spec := mcp.LocalQueueSpec{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:         "task-123",
		TaskSpec:       []byte(`{"title":"hello"}`),
		RequiredEngine: "codex",
		ProjectRoot:    "/path/to/repo",
		Contract: coreexec.TaskContract{
			ExecutionTimeout: 5 * 60 * 1e9, // 5 minutes in ns; coreexec uses time.Duration
			RevisionBudget:   3,
			GateNames:        []string{"code_review"},
			WorkspaceMode:    "worktree",
			Model:            "claude-sonnet",
		},
		Workflow: &coreexec.WorkflowSpec{
			ProcessName: "software-engineering",
			StartState:  "todo",
			TargetState: "completed",
		},
	}

	if err := enq.Enqueue(ctx, spec); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	var (
		status      string
		taskID      string
		projectRoot string
		payload     []byte
	)
	if err := store.DB().QueryRowContext(ctx,
		`SELECT status, task_id, project_root, task_spec FROM task_queue WHERE task_id = ?`,
		"task-123",
	).Scan(&status, &taskID, &projectRoot, &payload); err != nil {
		t.Fatalf("query task_queue: %v", err)
	}
	if status != "pending" {
		t.Fatalf("status = %q, want pending", status)
	}
	if taskID != "task-123" {
		t.Fatalf("task_id = %q, want task-123", taskID)
	}
	if projectRoot != "/path/to/repo" {
		t.Fatalf("project_root = %q, want /path/to/repo", projectRoot)
	}

	// Decode the JSON payload and assert the shape the daemon worker
	// reads back (queuedTaskPayload in plugin SQLite queue.go).
	var decoded struct {
		TaskSpec       json.RawMessage        `json:"task_spec"`
		RequiredEngine string                 `json:"required_engine,omitempty"`
		Contract       coreexec.TaskContract  `json:"contract"`
		Workflow       *coreexec.WorkflowSpec `json:"workflow,omitempty"`
	}
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	if decoded.RequiredEngine != "codex" {
		t.Fatalf("payload required_engine = %q, want codex", decoded.RequiredEngine)
	}
	if string(decoded.TaskSpec) != `{"title":"hello"}` {
		t.Fatalf("payload task_spec = %s, want {\"title\":\"hello\"}", string(decoded.TaskSpec))
	}
	if decoded.Contract.Model != "claude-sonnet" {
		t.Fatalf("payload contract.Model = %q, want claude-sonnet", decoded.Contract.Model)
	}
	if decoded.Contract.RevisionBudget != 3 {
		t.Fatalf("payload contract.RevisionBudget = %d, want 3", decoded.Contract.RevisionBudget)
	}
	if decoded.Workflow == nil {
		t.Fatalf("payload workflow is nil")
	}
	if decoded.Workflow.ProcessName != "software-engineering" {
		t.Fatalf("payload workflow.ProcessName = %q, want software-engineering", decoded.Workflow.ProcessName)
	}
}

// TestSQLiteEnqueuer_NilDBReturnsError covers the early-startup path
// where the host wires the enqueuer before the lazy SQLite store has
// been initialized. The constructor must not panic; the first Enqueue
// call surfaces a useful error.
func TestSQLiteEnqueuer_NilDBReturnsError(t *testing.T) {
	enq := enqueue.NewSQLiteEnqueuer(nil)
	if enq == nil {
		t.Fatalf("NewSQLiteEnqueuer(nil) returned nil; expected non-nil enqueuer with deferred error")
	}
	err := enq.Enqueue(context.Background(), mcp.LocalQueueSpec{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "x", TaskSpec: []byte(`{}`)})
	if err == nil {
		t.Fatalf("Enqueue with nil DB succeeded; expected an error")
	}
}

// TestSQLiteEnqueuer_EmptyProjectRootIsUnscoped preserves the original
// pre-routing behavior — an empty project_root means "any worker may
// lease this row". Regression guard for the most-likely break path.
func TestSQLiteEnqueuer_EmptyProjectRootIsUnscoped(t *testing.T) {
	store := newTestDB(t)
	enq := enqueue.NewSQLiteEnqueuer(store.DB())
	ctx := context.Background()

	if err := enq.Enqueue(ctx, mcp.LocalQueueSpec{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:         "unscoped",
		TaskSpec:       []byte(`{}`),
		RequiredEngine: "codex",
	}); err != nil {
		t.Fatalf("Enqueue: %v", err)
	}

	var projectRoot string
	if err := store.DB().QueryRowContext(ctx,
		`SELECT project_root FROM task_queue WHERE task_id = ?`, "unscoped",
	).Scan(&projectRoot); err != nil {
		t.Fatalf("query project_root: %v", err)
	}
	if projectRoot != "" {
		t.Fatalf("project_root = %q, want empty (unscoped routing)", projectRoot)
	}
}

// TestSQLiteEnqueuer_RefusesEmptyRequiredEngine is the storage-boundary backstop:
// a caller that bypasses the host's LocalEnqueuer validation (or a future caller
// that forgets it) still cannot write a task_queue row whose required engine is
// empty. The empty engine is encoded into the queue payload, where the worker
// would later read it as `engine "" not registered`, so the row is unrunnable.
func TestSQLiteEnqueuer_RefusesEmptyRequiredEngine(t *testing.T) {
	store := newTestDB(t)
	enq := enqueue.NewSQLiteEnqueuer(store.DB())
	ctx := context.Background()

	err := enq.Enqueue(ctx, mcp.LocalQueueSpec{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:         "task-empty-engine",
		TaskSpec:       []byte(`{}`),
		RequiredEngine: "",
		Contract:       coreexec.TaskContract{ExecutionTimeout: 15 * time.Minute, RevisionBudget: 1, WorkspaceMode: "worktree"},
	})
	if err == nil {
		t.Fatal("SQLiteEnqueuer.Enqueue with an empty RequiredEngine returned nil; want a refusal")
	}
	if !strings.Contains(err.Error(), "required engine") {
		t.Errorf("error = %q, want it to name the missing required engine", err)
	}

	// No row may exist for the task. Query the row count directly so the
	// assertion does not depend on a specific scan shape.
	var count int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM task_queue WHERE task_id = ?`, "task-empty-engine").Scan(&count); err != nil {
		t.Fatalf("count task_queue rows: %v", err)
	}
	if count != 0 {
		t.Errorf("task_queue rows for the task = %d, want 0 on refusal", count)
	}
}
