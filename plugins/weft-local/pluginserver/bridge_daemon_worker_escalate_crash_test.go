package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

// TestDaemonWorker_EscalateCrashBeforeSweepDoesNotReissueLease is the
// deterministic reproduction of the leaked-lease defect.
//
// The job's escalation and the queue row's terminal transition are two commits
// in two files: reporter.Escalate pauses the task, writes the escalations row to
// .weft/daemon.db, and releases the claim; the queue row is only released later
// by handleEscalate's sweepQueue. A plugin that dies in that gap leaves the row
// 'leased'. When the lease then expires, LeaseTask's reclaim branch selects
// expired 'leased' rows with NO task-state check, hands the row out again, and
// the already-escalated workload re-runs.
//
// This test drives the gap exactly: it performs everything handleEscalate does
// BEFORE sweepQueue, then SKIPS the sweep to model the crash. No sleeps and no
// timing luck — expiry is forced with one UPDATE, and the restarted plugin is a
// fresh leaser over the same store.
func TestDaemonWorker_EscalateCrashBeforeSweepDoesNotReissueLease(t *testing.T) {
	store, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, store, root)
	ctx := context.Background()

	// A real task row, enqueued so the queue row references it. The task starts
	// 'todo', which is a work state: this row is legitimately leasable.
	proj, err := service.NewProjectService(store).Create(ctx, model.CreateProject{Name: "escalate crash project"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	task, err := b.snapshotBinding().taskSvc.Create(ctx, model.CreateTask{
		ProjectID: proj.ID,
		Title:     "escalate then crash",
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if err := b.ownerLeaser().Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     task.ID,
		RawPayload: json.RawMessage(`{"prompt":"escalated work","required_engine":"engine"}`),
	}); err != nil {
		t.Fatalf("enqueue task: %v", err)
	}

	// Lease through the ordinary path, then ack it so the task is in a real
	// work state owned by the leasing worker. Both are the backend's own
	// operations; the RPC layer is not needed to reproduce the defect.
	lease, err := b.ownerLeaser().LeaseTask(ctx)
	if err != nil {
		t.Fatalf("initial lease: %v", err)
	}
	if lease.TaskID != task.ID {
		t.Fatalf("initial lease handed out task %q, want %q", lease.TaskID, task.ID)
	}
	if _, err := b.snapshotBinding().taskSvc.Claim(ctx, task.ID, b.ownerID()); err != nil {
		t.Fatalf("claim leased task: %v", err)
	}
	assertEscalateCrashQueueStatus(t, store, task.ID, "leased")

	// The escalation COMMIT, and nothing after it: exactly what handleEscalate
	// calls before sweepQueue. This pauses the task, writes the escalations row
	// to .weft/daemon.db, and releases the claim.
	if err := b.ownerReporter().Escalate(ctx, task.ID, executor.EscalationEvent{
		TaskID:   task.ID,
		Reason:   executor.EscalationReasonHumanReviewRequest,
		Question: "which way?",
		Options:  []string{"a", "b"},
	}); err != nil {
		t.Fatalf("escalate task: %v", err)
	}

	// The reproduction is only meaningful if the escalation really committed:
	// the task must have left the work states and the escalations row must
	// exist. Without these checks a green run could be an escalation that
	// silently did nothing.
	assertEscalationCommitted(t, b, task.ID)

	// The crash: sweepQueue never runs. Before the fix this left the row
	// 'leased' and the restarted worker picked the escalated work back up.
	// Force the lease to expire — the established test seam, no sleeping.
	if _, err := store.DB().ExecContext(ctx,
		`UPDATE task_queue SET lease_expires_at = datetime('now','-1 hour') WHERE task_id = ?`,
		task.ID,
	); err != nil {
		t.Fatalf("expire lease: %v", err)
	}

	// The restarted plugin, modelled as a FRESH leaser over the same root. The
	// new worker must not be handed work that a human already owns. The row may
	// have been closed by the pause itself or refused at lease time; either way
	// it must not come back.
	restarted, err := b.caps.NewTaskLeaser("restarted-worker", b.snapshotBinding().root, []string{"codex", "engine"})
	if err != nil {
		t.Fatalf("build restarted leaser: %v", err)
	}
	reissued, err := restarted.LeaseTask(ctx)
	if !errors.Is(err, sqlite.ErrQueueEmpty) {
		if err != nil {
			t.Fatalf("after the crash the expired row was re-leased (err=%v): the escalated work was handed out again", err)
		}
		t.Fatalf("escalated work was handed out AGAIN: the expired row re-leased task %q, want ErrQueueEmpty — the escalated row stayed leasable", reissued.TaskID)
	}
	if reissued != nil {
		t.Fatalf("LeaseTask returned a record alongside ErrQueueEmpty: %+v", reissued)
	}
	assertEscalateCrashQueueStatus(t, store, task.ID, "failed")
}

// TestDaemonWorker_EscalateCommitsQueueRowAtomically is the PRIMARY half on its
// own: the pause and the queue row's terminal transition land in one sdlc.db
// transaction, so the row is already terminal (its terminal_at recorded and its
// lease expiry cleared, with the lease history preserved) BEFORE any sweep.
// Against the pre-fix code this fails with a 'leased' row.
func TestDaemonWorker_EscalateCommitsQueueRowAtomically(t *testing.T) {
	store, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, store, root)
	ctx := context.Background()
	task := seedEscalateCrashTask(t, b, store, ctx)

	if err := b.ownerReporter().Escalate(ctx, task.ID, executor.EscalationEvent{
		TaskID:   task.ID,
		Reason:   executor.EscalationReasonHumanReviewRequest,
		Question: "which way?",
		Options:  []string{"a", "b"},
	}); err != nil {
		t.Fatalf("escalate task: %v", err)
	}
	assertEscalationCommitted(t, b, task.ID)
	assertEscalateCrashQueueStatus(t, store, task.ID, "failed")
	assertTerminalQueueColumns(t, store, task.ID)
}

// TestDaemonWorker_EscalateCommitsQueueRowAtomicallyAfterRegisterToNewRoot
// guards a semantic merge hazard: a rebuild of the worker's task service on
// register must keep the atomic escalation pause.
//
// worker_register rebinds the backend to the registered worker identity and
// project root. In production the boot root and the registered root coincide, so
// the task service is normally the one built at construction. Registration is
// nonetheless allowed to arrive with a DIFFERENT root, and whatever code path
// rebuilds the worker's task service for that new root must re-install the
// escalation-pause store: a rebuilt service that silently loses it pauses the
// task while leaving the queue row leasable, and no textual merge conflict
// would reveal the omission. This test therefore drives the pause through the
// post-register service and asserts the row is already terminal with no sweep.
func TestDaemonWorker_EscalateCommitsQueueRowAtomicallyAfterRegisterToNewRoot(t *testing.T) {
	store, bootRoot := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, store, bootRoot)
	ctx := context.Background()

	// Register into a root that DIFFERS from the boot root, so any task service
	// the register path installs is built for a new root.
	registeredRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(registeredRoot, ".weft"), 0o755); err != nil {
		t.Fatalf("prepare registered root: %v", err)
	}
	if err := b.bindOwner("registered-worker", registeredRoot, []string{"codex", "engine"}); err != nil {
		t.Fatalf("bind registered owner: %v", err)
	}
	b.markRegistered()

	proj, err := service.NewProjectService(store).Create(ctx, model.CreateProject{Name: "registered root project"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	taskSvc := b.snapshotBinding().taskSvc
	task, err := taskSvc.Create(ctx, model.CreateTask{
		ProjectID: proj.ID,
		Title:     "escalate after register",
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	// The registered leaser is root-scoped, so the row must carry the
	// registered root to be a candidate for it.
	if err := b.ownerLeaser().Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:      task.ID,
		RawPayload:  json.RawMessage(`{"prompt":"escalated work","required_engine":"engine"}`),
		ProjectRoot: registeredRoot,
	}); err != nil {
		t.Fatalf("enqueue task: %v", err)
	}
	row, err := b.ownerLeaser().LeaseTask(ctx)
	if err != nil {
		t.Fatalf("initial lease: %v", err)
	}
	if _, err := taskSvc.Claim(ctx, task.ID, b.ownerID()); err != nil {
		t.Fatalf("claim leased task: %v", err)
	}
	lease := executor.TaskLease{TaskID: task.ID, LeaseToken: row.LeaseToken, LeaseGeneration: row.LeaseGeneration, Run: row.Run}
	if err := b.bindExecution(ctx, &lease, row.RowID, row.LeaseGeneration); err != nil {
		t.Fatal(err)
	}
	assertEscalateCrashQueueStatus(t, store, task.ID, "leased")

	if err := b.ownerReporter().Escalate(ctx, task.ID, executor.EscalationEvent{
		TaskID:   task.ID,
		Reason:   executor.EscalationReasonHumanReviewRequest,
		Question: "which way?",
		Options:  []string{"a", "b"},
	}); err != nil {
		t.Fatalf("escalate task: %v", err)
	}
	assertEscalationCommitted(t, b, task.ID)
	assertEscalateCrashQueueStatus(t, store, task.ID, "failed")
	assertTerminalQueueColumns(t, store, task.ID)
}

// seedEscalateCrashTask creates, enqueues, leases and claims one task for the
// escalation tests, leaving it in a real work state owned by the leasing worker.
func seedEscalateCrashTask(t *testing.T, b *daemonWorkerBackend, store *sqlite.SQLiteStore, ctx context.Context) *model.Task {
	t.Helper()
	proj, err := service.NewProjectService(store).Create(ctx, model.CreateProject{Name: "escalate crash project"})
	if err != nil {
		t.Fatalf("create project: %v", err)
	}
	task, err := b.snapshotBinding().taskSvc.Create(ctx, model.CreateTask{
		ProjectID: proj.ID,
		Title:     "escalate then crash",
		Status:    string(model.TaskStatusTodo),
	})
	if err != nil {
		t.Fatalf("create task: %v", err)
	}
	if err := b.ownerLeaser().Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(),
		TaskID:     task.ID,
		RawPayload: json.RawMessage(`{"prompt":"escalated work","required_engine":"engine"}`),
	}); err != nil {
		t.Fatalf("enqueue task: %v", err)
	}
	row, err := b.ownerLeaser().LeaseTask(ctx)
	if err != nil {
		t.Fatalf("initial lease: %v", err)
	}
	if _, err := b.snapshotBinding().taskSvc.Claim(ctx, task.ID, b.ownerID()); err != nil {
		t.Fatalf("claim leased task: %v", err)
	}
	lease := executor.TaskLease{TaskID: task.ID, LeaseToken: row.LeaseToken, LeaseGeneration: row.LeaseGeneration, Run: row.Run}
	if err := b.bindExecution(ctx, &lease, row.RowID, row.LeaseGeneration); err != nil {
		t.Fatal(err)
	}
	assertEscalateCrashQueueStatus(t, store, task.ID, "leased")
	return task
}

// assertEscalationCommitted proves the escalation really crossed both files,
// so a green run cannot be an escalation that silently did nothing.
func assertEscalationCommitted(t *testing.T, b *daemonWorkerBackend, taskID string) {
	t.Helper()
	escalated, err := b.snapshotBinding().taskSvc.Get(context.Background(), taskID)
	if err != nil {
		t.Fatalf("get task after escalation: %v", err)
	}
	if escalated.Status == model.TaskStatusTodo || escalated.Status == model.TaskStatusClaimed ||
		escalated.Status == model.TaskStatusInProgress {
		t.Fatalf("task status after escalation = %q, still a work state: the escalation did not commit, so a green run would prove nothing", escalated.Status)
	}
	escStore, err := daemonesc.NewStore(filepath.Join(b.snapshotBinding().root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatalf("open escalation store for verification: %v", err)
	}
	t.Cleanup(func() { _ = escStore.Close() })
	pending, err := escStore.CountPendingEscalations(context.Background())
	if err != nil {
		t.Fatalf("count pending escalations: %v", err)
	}
	if pending == 0 {
		t.Fatal("no escalations row in .weft/daemon.db: the escalation did not commit, so a green run would prove nothing")
	}
}

// assertTerminalQueueColumns pins the terminal-row contract after an escalation
// pause through the real path: the row records when the dispatch ended and keeps
// its last lease holder; only the ended lease's expiry is cleared. It fails
// loudly on any nil dereference, so a missing row cannot be mistaken for a pass.
func assertTerminalQueueColumns(t *testing.T, store *sqlite.SQLiteStore, taskID string) {
	t.Helper()
	var leasedAt, leasedBy, expiresAt, terminalAt *string
	if err := store.DB().QueryRow(
		`SELECT leased_at, leased_by, lease_expires_at, terminal_at FROM task_queue WHERE task_id = ?`, taskID,
	).Scan(&leasedAt, &leasedBy, &expiresAt, &terminalAt); err != nil {
		t.Fatalf("read terminal queue columns after escalation: %v", err)
	}
	if leasedAt == nil || leasedBy == nil || terminalAt == nil {
		t.Fatalf("terminal row = (leased_at=%v, leased_by=%v, terminal_at=%v), want the lease history and terminal time preserved",
			leasedAt, leasedBy, terminalAt)
	}
	if expiresAt != nil {
		t.Fatalf("lease_expires_at = %q, want NULL: the ended lease must not stay expirable", *expiresAt)
	}
}

// assertEscalateCrashQueueStatus fails when the queue row for taskID is not the
// expected value, so a missing row can never be mistaken for a pass.
func assertEscalateCrashQueueStatus(t *testing.T, store *sqlite.SQLiteStore, taskID, want string) {
	t.Helper()
	var status string
	err := store.DB().QueryRow(
		`SELECT status FROM task_queue WHERE task_id = ?`, taskID).Scan(&status)
	if err != nil {
		t.Fatalf("read queue status for %s: %v", taskID, err)
	}
	if status != want {
		t.Fatalf("queue status for %s = %q, want %q", taskID, status, want)
	}
}

// newEscalateCrashStore opens a real SQLite store in its own temp dir and
// returns that dir: the backend needs it as the plugin project root so the
// first escalation can open <root>/.weft/daemon.db.
func newEscalateCrashStore(t *testing.T) (*sqlite.SQLiteStore, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := sqlite.New(dir+"/escalate-crash.db", dir, false)
	if err != nil {
		t.Fatalf("open sqlite store: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, dir
}

// newEscalateCrashBackend builds a real worker backend over the store, rooted
// at root. The leaser is therefore scoped to that root; the enqueued row carries
// an empty project_root, which a scoped leaser accepts (unscoped rows stay
// leasable at any root).
func newEscalateCrashBackend(t *testing.T, store *sqlite.SQLiteStore, root string, declared ...bool) *daemonWorkerBackend {
	t.Helper()
	plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatalf("construct plugin: %v", err)
	}
	b, err := newTestDaemonWorkerBackend(plugin)
	if err != nil {
		t.Fatalf("construct worker backend: %v", err)
	}
	// AC 9: undeclared providers retain legacy expiry/settlement semantics.
	// Select that test policy before registration, never via a worker label.
	if len(declared) != 0 {
		b.processDrainDeclared = declared[0]
	}
	params, err := json.Marshal(daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: b.ownerID(), Labels: map[string]string{worker.ProjectRootLabel: root}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.handleRegister(t.Context(), params); err != nil {
		t.Fatal(err)
	}
	return b
}
