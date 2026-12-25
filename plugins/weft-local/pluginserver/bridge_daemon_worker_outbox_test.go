package pluginserver

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	daemonesc "wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/redaction"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/escalationoutbox"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

// A test-owned table lets the pre-outbox implementation reach the behavioral
// assertions. Production schema creation is independently tested in sqlite.
func prepareOutboxTestTable(t *testing.T, s *sqlite.SQLiteStore) {
	t.Helper()
	_, err := s.DB().Exec(`CREATE TABLE IF NOT EXISTS pending_escalations (
 pause_id TEXT PRIMARY KEY, task_id TEXT NOT NULL, project_root TEXT NOT NULL,
 payload_version INTEGER NOT NULL, event_json TEXT NOT NULL, created_at TEXT NOT NULL, consumed_at TEXT)`)
	if err != nil {
		t.Fatal(err)
	}
}

func outboxEvent() executor.EscalationEvent {
	return executor.EscalationEvent{Reason: executor.EscalationReasonHumanReviewRequest,
		Question: "which path?", Options: []string{"continue", "stop"},
		Metadata: map[string]string{"worktree_path": "/inspection/retained", "workflow_state": "escalated", "unavailability_class": "unavailable"}}
}
func sendOutboxEvent(b *daemonWorkerBackend, taskID string, evt executor.EscalationEvent) error {
	b.mu.Lock()
	var binding executor.LeaseBinding
	for _, capture := range b.executions {
		if capture.binding.TaskID == taskID {
			binding = capture.binding
			break
		}
	}
	b.mu.Unlock()
	raw, err := json.Marshal(coreproto.WorkerEscalateParams{WorkerExecutionBinding: coreproto.BindingFromContext(executor.WithLeaseBinding(context.Background(), binding)), LeaseToken: binding.Lease.Token, Event: evt})
	if err != nil {
		return err
	}
	_, err = b.handleEscalate(context.Background(), raw)
	return err
}
func outboxCount(t *testing.T, s *sqlite.SQLiteStore, consumed bool) int {
	t.Helper()
	predicate := "IS NULL"
	if consumed {
		predicate = "IS NOT NULL"
	}
	var n int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM pending_escalations WHERE consumed_at ` + predicate).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
func readOutboxEscalations(t *testing.T, root string) []*daemonesc.Escalation {
	t.Helper()
	s, err := daemonesc.NewStore(filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	rows, err := s.ListAllEscalations(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
func restartOutboxBackend(t *testing.T, s *sqlite.SQLiteStore, root string) *sqlite.SQLiteStore {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := sqlite.New(filepath.Join(root, "escalate-crash.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	plugin, err := weftlocal.New("", weftlocal.WithStore(reopened), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry()
	RegisterDaemonWorkerHandlers(registry, plugin)
	// A non-registration first request must perform startup recovery.
	if _, err := registry.HandleRequest(context.Background(), "restart", "daemon", "worker_lease", redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1})); err == nil || !strings.Contains(err.Error(), daemonproto.CodeNotRegistered) {
		t.Fatal(err)
	}
	return reopened
}

func TestWorkerOutboxAtomicPause(t *testing.T) {
	t.Parallel()
	s, root := newEscalateCrashStore(t)
	prepareOutboxTestTable(t, s)
	b := newEscalateCrashBackend(t, s, root)
	task := seedEscalateCrashTask(t, b, s, context.Background())
	path := filepath.Join(root, ".weft", "daemon.db")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	if err := sendOutboxEvent(b, task.ID, outboxEvent()); err == nil {
		t.Fatal("expected daemon write failure")
	}
	current, err := s.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != model.TaskStatusEscalated || current.ClaimedBy != "" {
		t.Fatalf("pause did not commit: %+v", current)
	}
	assertEscalateCrashQueueStatus(t, s, task.ID, "failed")
	if n := outboxCount(t, s, false); n != 1 {
		t.Fatalf("durable pending intents = %d, want 1 after committed pause", n)
	}
	var history int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM task_status_log WHERE task_id=? AND to_status='escalated'`, task.ID).Scan(&history); err != nil {
		t.Fatal(err)
	}
	if history != 1 {
		t.Fatalf("pause history = %d, want 1", history)
	}
}

func TestWorkerOutboxInsertFailureRollsBackPause(t *testing.T) {
	t.Parallel()
	s, root := newEscalateCrashStore(t)
	prepareOutboxTestTable(t, s)
	b := newEscalateCrashBackend(t, s, root)
	task := seedEscalateCrashTask(t, b, s, context.Background())
	task, err := s.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB().Exec(`CREATE TRIGGER reject_intent BEFORE INSERT ON pending_escalations BEGIN SELECT RAISE(ABORT,'injected outbox insert failure'); END`); err != nil {
		t.Fatal(err)
	}
	err = sendOutboxEvent(b, task.ID, outboxEvent())
	if err == nil || !strings.Contains(err.Error(), "injected outbox insert failure") {
		t.Fatalf("outbox insert failure was not propagated: %v", err)
	}
	current, err := s.GetTask(context.Background(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if current.Status != task.Status || current.ClaimedBy != task.ClaimedBy || !current.UpdatedAt.Equal(task.UpdatedAt) {
		t.Fatalf("failed outbox insert changed task: before=%+v after=%+v", task, current)
	}
	// The handler's existing best-effort sweep can terminalize the queue after
	// the atomic operation fails; the storage-level test pins queue rollback.
	if n := outboxCount(t, s, false); n != 0 {
		t.Fatalf("pending intents = %d, want 0", n)
	}
	var history int
	if err := s.DB().QueryRow(`SELECT COUNT(*) FROM task_status_log WHERE task_id=? AND to_status='escalated'`, task.ID).Scan(&history); err != nil {
		t.Fatal(err)
	}
	if history != 0 {
		t.Fatalf("rolled-back pause left %d history rows", history)
	}
}

func TestWorkerOutboxNormalAndRestart(t *testing.T) {
	t.Parallel()
	s, root := newEscalateCrashStore(t)
	prepareOutboxTestTable(t, s)
	b := newEscalateCrashBackend(t, s, root)
	task := seedEscalateCrashTask(t, b, s, context.Background())
	evt := outboxEvent()
	if err := sendOutboxEvent(b, task.ID, evt); err != nil {
		t.Fatal(err)
	}
	if n := outboxCount(t, s, true); n != 1 {
		t.Fatalf("consumed intents = %d, want 1 after normal delivery", n)
	}
	rows := readOutboxEscalations(t, root)
	if len(rows) != 1 {
		t.Fatalf("rows=%d", len(rows))
	}
	first := rows[0]
	if first.Metadata["weft_local_pause_id"] == "" {
		t.Fatal("daemon escalation lacks pause ID")
	}
	s = restartOutboxBackend(t, s, root)
	rows = readOutboxEscalations(t, root)
	if len(rows) != 1 || !reflect.DeepEqual(first, rows[0]) {
		t.Fatalf("normal escalation recreated: %+v", rows)
	}
	if outboxCount(t, s, false) != 0 {
		t.Fatal("normal delivery left pending intent")
	}
	if _, ok := evt.Metadata["weft_local_pause_id"]; ok {
		t.Fatal("input metadata mutated")
	}
}

func TestWorkerOutboxRecoverSkippedWrite(t *testing.T) {
	t.Parallel()
	s, root := newEscalateCrashStore(t)
	prepareOutboxTestTable(t, s)
	b := newEscalateCrashBackend(t, s, root)
	task := seedEscalateCrashTask(t, b, s, context.Background())
	path := filepath.Join(root, ".weft", "daemon.db")
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
	evt := outboxEvent()
	if err := sendOutboxEvent(b, task.ID, evt); err == nil {
		t.Fatal("expected skipped escalation write")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	s = restartOutboxBackend(t, s, root)
	rows := readOutboxEscalations(t, root)
	if len(rows) != 1 {
		t.Fatalf("recovery escalation rows = %d, want 1", len(rows))
	}
	got := rows[0]
	if got.Question != evt.Question || !reflect.DeepEqual(got.Options, []string{"continue", "stop", "investigate manually"}) || got.WorktreePath != evt.Metadata["worktree_path"] || got.Metadata["weft_local_pause_id"] == "" {
		t.Fatalf("recreated payload differs: %+v", got)
	}
	for key, value := range evt.Metadata {
		if got.Metadata[key] != value {
			t.Fatalf("metadata %s lost", key)
		}
	}
	if outboxCount(t, s, true) != 1 {
		t.Fatal("recreated row was not consumed")
	}
	s = restartOutboxBackend(t, s, root)
	rows = readOutboxEscalations(t, root)
	if len(rows) != 1 || !reflect.DeepEqual(got, rows[0]) {
		t.Fatal("second restart duplicated or changed escalation")
	}
	assertEscalateCrashQueueStatus(t, s, task.ID, "failed")
}

func TestWorkerOutboxRecoverBeforeConsumed(t *testing.T) {
	t.Parallel()
	for _, resolved := range []bool{false, true} {
		t.Run(map[bool]string{false: "pending", true: "resolved"}[resolved], func(t *testing.T) {
			s, root := newEscalateCrashStore(t)
			prepareOutboxTestTable(t, s)
			b := newEscalateCrashBackend(t, s, root)
			task := seedEscalateCrashTask(t, b, s, context.Background())
			if _, err := s.DB().Exec(`CREATE TRIGGER reject_consumption BEFORE UPDATE OF consumed_at ON pending_escalations BEGIN SELECT RAISE(ABORT,'injected consumption failure'); END`); err != nil {
				t.Fatal(err)
			}
			err := sendOutboxEvent(b, task.ID, outboxEvent())
			if err == nil || !strings.Contains(err.Error(), "injected consumption failure") {
				t.Fatalf("consumption failure was not propagated: %v", err)
			}
			rows := readOutboxEscalations(t, root)
			if len(rows) != 1 {
				t.Fatalf("before restart rows=%d", len(rows))
			}
			if resolved {
				db, err := daemonesc.NewStore(filepath.Join(root, ".weft", "daemon.db"))
				if err != nil {
					t.Fatal(err)
				}
				_, err = db.ResolveEscalation(context.Background(), rows[0].ID, "continue", "human")
				_ = db.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			before := readOutboxEscalations(t, root)[0]
			if outboxCount(t, s, false) != 1 {
				t.Fatal("consumption failure lost pending intent")
			}
			if _, err := s.DB().Exec(`DROP TRIGGER reject_consumption`); err != nil {
				t.Fatal(err)
			}
			s = restartOutboxBackend(t, s, root)
			rows = readOutboxEscalations(t, root)
			if len(rows) != 1 || !reflect.DeepEqual(before, rows[0]) {
				t.Fatalf("recovery duplicated or changed persisted escalation: %+v", rows)
			}
			if outboxCount(t, s, true) != 1 {
				t.Fatal("existing row not consumed")
			}
		})
	}
}

func TestWorkerOutboxInteractivePauseNeverRecreated(t *testing.T) {
	t.Parallel()
	s, root := newEscalateCrashStore(t)
	prepareOutboxTestTable(t, s)
	b := newEscalateCrashBackend(t, s, root)
	task := seedEscalateCrashTask(t, b, s, context.Background())
	// Manual intervention uses the public task service, never a retired
	// acquisition-less scheduler RPC. This task has no scheduler head.
	if _, err := newRootTaskService(s, root).PauseTask(context.Background(), task.ID, service.TaskPauseCommand{Force: true, ChangedBy: "operator", Reason: "manual pause"}); err != nil {
		t.Fatal(err)
	}

	s = restartOutboxBackend(t, s, root)
	if n := outboxCount(t, s, false) + outboxCount(t, s, true); n != 0 {
		t.Fatalf("interactive pause created %d intents", n)
	}
	if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !os.IsNotExist(err) {
		t.Fatalf("interactive pause created daemon.db: %v", err)
	}
}

func storedGatePrompt(t *testing.T, finding string) *daemonesc.Escalation {
	t.Helper()
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	e := outboxEvent()
	ctx := executor.WithDiagnosticSanitizer(t.Context(), redaction.SanitizeDiagnostic)
	executor.GateReviewPrompt(ctx, executor.EscalationPromptInput{Gate: "verification", Findings: []gate.Violation{{Description: finding}}}, []any{workflow.ViolationPolicy{ActionClass: workflow.ActionEscalate}}, workflow.NewProvider()).Apply(&e)
	raw, err := json.Marshal(coreproto.WorkerEscalateParams{LeaseToken: "fixture", Event: e})
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := coreproto.DecodeWorkerEscalateParams(raw)
	if err != nil {
		t.Fatal(err)
	}
	_, pending, err := storage.FreezeEscalationIntent("fixture", root, "pause", decoded.Event, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	record, err := escalationoutbox.Record(*pending)
	if err != nil {
		t.Fatal(err)
	}
	store, err := daemonesc.NewStore(filepath.Join(root, ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := store.CreateEscalation(t.Context(), record)
	if closeErr := store.Close(); err != nil || closeErr != nil {
		t.Fatal(err, closeErr)
	}
	rows := readOutboxEscalations(t, root)
	if len(rows) != 1 || rows[0].ID != first.ID || !reflect.DeepEqual(rows[0].Options, record.Options) || !reflect.DeepEqual(rows[0].Metadata, record.Metadata) || rows[0].Question != e.Question {
		t.Fatal("delivery changed on restart")
	}
	return rows[0]
}

func TestLegacyEscalationPromptRoundTrip(t *testing.T) {
	row := storedGatePrompt(t, strings.Repeat("broken ", 100))
	raw, err := json.Marshal(coreproto.TaskCreateEscalationParams{TaskID: row.TaskID, Question: row.Question, Options: row.Options, Metadata: row.Metadata})
	if err != nil {
		t.Fatal(err)
	}
	got, err := coreproto.DecodeTaskCreateEscalationParams(raw)
	if err != nil || got.Question != row.Question || !strings.Contains(got.Question, "verification. broken") {
		t.Fatalf("legacy decode length=%d err=%v", len(row.Question), err)
	}
	for _, n := range []int{512, 513} {
		q := strings.Repeat("x", n)
		got.Question = q
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		_, err = coreproto.DecodeTaskCreateEscalationParams(raw)
		if (err == nil) != (n == 512) {
			t.Fatalf("lifecycle length %d: %v", n, err)
		}
		view := coreproto.OutsideDecisionView{ID: row.ID, EntityRef: row.TaskID, Revision: "first", Origin: "run", OutcomeID: "outcome", Question: q, Options: row.Options, Metadata: row.Metadata, CreatedAt: row.CreatedAt.UTC(), ConsumptionState: "unclaimed"}
		raw, err = json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		_, err = coreproto.DecodeOutsideDecisionView(raw)
		if (err == nil) != (n == 512) {
			t.Fatalf("outside decision length %d: %v", n, err)
		}
	}
}

func TestStoredFindingRedacted(t *testing.T) {
	secret := "sk-" + strings.Repeat("x", 20)
	row := storedGatePrompt(t, strings.Repeat("a", 170)+" safe "+secret)
	for _, s := range []string{row.Question, row.Metadata["decision_description"]} {
		if strings.Contains(s, secret) || !strings.Contains(s, "safe [REDACTED]") {
			t.Error("stored field did not mask token")
		}
	}
}

func TestGateFindingDetailInPendingLists(t *testing.T) {
	s, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, s, root)
	task := seedEscalateCrashTask(t, b, s, t.Context())
	ctx := executor.WithDiagnosticSanitizer(t.Context(), func(raw string) string {
		return redaction.SanitizeDiagnosticForPublication(raw, []string{root})
	})
	secret := "sk-" + strings.Repeat("x", 20)
	msg := strings.Repeat("cache over budget. ", 35) + secret + " " + root + "/config GOCACHE='/private/cache/build' go clean -cache"
	e := outboxEvent()
	executor.GateReviewPrompt(ctx, executor.EscalationPromptInput{Gate: "verification", Findings: []gate.Violation{{Description: msg}}}, []any{workflow.ViolationPolicy{ActionClass: workflow.ActionEscalate, Question: "Retry?"}}, workflow.NewProvider()).Apply(&e)
	if err := sendOutboxEvent(b, task.ID, e); err != nil {
		t.Fatal(err)
	}
	p, err := weftlocal.New("", weftlocal.WithStore(s), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	read := func(tool string, params map[string]string, dst any) {
		t.Helper()
		params["task_id"] = task.ID
		args, err := json.Marshal(params)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.HandleRequest(t.Context(), tool, args)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			t.Fatal(err)
		}
	}
	var page struct{ Items []model.HumanDecisionRequest }
	read("decisions", map[string]string{"action": "list", "view": "requests", "project_id": task.ProjectID}, &page)
	var inbox struct{ Data []daemonesc.Escalation }
	read("tasks", map[string]string{"action": "list_escalations"}, &inbox)
	if len(page.Items) != 1 || len(inbox.Data) != 1 {
		t.Fatalf("requests=%d pending=%d", len(page.Items), len(inbox.Data))
	}
	req, row := page.Items[0], inbox.Data[0]
	if req.EscalationID != row.ID || req.Question != row.Question || req.State != "pending" || !strings.HasPrefix(req.Question, "Retry? ") || !strings.Contains(req.Question, "Question shortened.") || !strings.Contains(req.Question, "weft worker escalations") || !strings.Contains(req.Question, "metadata.finding_detail") {
		t.Fatal(req.Question)
	}
	detail := row.Metadata["finding_detail"]
	if !strings.HasSuffix(detail, "[REDACTED] <root>/config GOCACHE='<path>' go clean -cache") || strings.Contains(detail, secret) || strings.Contains(detail, root) || strings.Contains(detail, "/private/cache") {
		t.Fatalf("unexpected published fixture: %q", detail)
	}
	store := daemonesc.NewLazyStore(filepath.Join(root, ".weft", "daemon.db"))
	defer func() { _ = store.Close() }()
	report, err := daemonesc.NewPendingReader(store, nil, nil).Read(t.Context())
	if err != nil || len(report.Escalations) != 1 || report.Escalations[0].ID != row.ID || report.Escalations[0].Metadata["finding_detail"] != detail {
		t.Fatalf("worker lookup failed: %v", err)
	}
}
