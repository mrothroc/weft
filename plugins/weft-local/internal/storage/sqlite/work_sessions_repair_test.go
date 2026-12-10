package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
)

func repairApply(t *testing.T, s *SQLiteStore) error {
	t.Helper()
	tx, err := s.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("rollback: %v", err)
		}
	}()
	if err := migrateV53ToV54(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func repairFixture(t *testing.T, s *SQLiteStore, status model.TaskStatus, correlated bool) *model.WorkSession {
	t.Helper()
	task := sessionTask(t, s)
	ws := sessionBegin(t, s, task.ID, "daemon.enqueue")
	completed := any(nil)
	if status == model.TaskStatusCompleted {
		completed = formatTime(time.Now().Add(time.Hour))
	}
	if _, err := s.db.Exec(`UPDATE tasks SET status=?,completed_at=? WHERE id=?`, status, completed, task.ID); err != nil {
		t.Fatal(err)
	}
	if correlated {
		payload := fmt.Sprintf(`{"task_spec":{"context":{"extra":{"work_session_id":%q}}}}`, ws.ID)
		if _, err := s.db.Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,project_root,terminal_at) VALUES(?,?,?,'failed',?,?)`, ws.ID, task.ID, payload, s.projectRoot, formatTime(ws.StartedAt.Add(time.Hour))); err != nil {
			t.Fatal(err)
		}
	}
	return ws
}
func TestWorkSessionRepairLegacyAttempts(t *testing.T) {
	s := newTestStore(t)
	closed := map[string]model.WorkSessionStatus{}
	for _, status := range []model.TaskStatus{model.TaskStatusCompleted, model.TaskStatusBlocked, model.TaskStatusCancelled, model.TaskStatusEscalated} {
		ws := repairFixture(t, s, status, status != model.TaskStatusCompleted)
		want := model.WorkSessionStatusEnded
		if status == model.TaskStatusCancelled {
			want = model.WorkSessionStatusCancelled
		}
		closed[ws.ID] = want
	}
	ambiguous := repairFixture(t, s, model.TaskStatusBlocked, false)
	fresh := repairFixture(t, s, model.TaskStatusCompleted, false)
	if _, err := s.db.Exec(`UPDATE tasks SET completed_at=? WHERE id=?`, formatTime(fresh.StartedAt.Add(-time.Hour)), fresh.TaskID); err != nil {
		t.Fatal(err)
	}
	live := sessionBegin(t, s, sessionTask(t, s).ID, "daemon.enqueue")
	duplicate := sessionBegin(t, s, live.TaskID, "daemon.worker")
	successor, err := s.BeginWorkSession(context.Background(), model.BeginWorkSession{TaskID: live.TaskID, AgentID: "new", RepoRoot: s.projectRoot, ExecutionSource: "daemon.redispatch", Metadata: map[string]string{"escalation_id": "repair", "previous_work_session_id": duplicate.ID}})
	if err != nil {
		t.Fatal(err)
	}
	before, err := s.GetWorkSession(context.Background(), successor.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := repairApply(t, s); err != nil {
		t.Fatal(err)
	}
	for id, want := range closed {
		got, err := s.GetWorkSession(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != want || got.EndedAt == nil || got.Metadata["lineage"] != "keep" {
			t.Fatalf("proven ended attempt remains active: %+v want=%s", got, want)
		}
	}
	for _, id := range []string{ambiguous.ID, fresh.ID} {
		got, err := s.GetWorkSession(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != model.WorkSessionStatusActive {
			t.Fatalf("ambiguous row was closed: %+v", got)
		}
	}
	after, err := s.GetWorkSession(context.Background(), successor.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("active positive-control row was closed or changed: before=%+v after=%+v", before, after)
	}
	for _, id := range []string{live.ID, duplicate.ID} {
		got, err := s.GetWorkSession(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != model.WorkSessionStatusAbandoned || got.Metadata["terminal_reason"] != "superseded" {
			t.Fatalf("superseded session remains active or reason lost: %+v", got)
		}
	}
	var version int
	if err := s.db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != SchemaVersion {
		t.Fatal("direct repair stamped version")
	}
}
func TestWorkSessionRepairDirectFunctionIdempotency(t *testing.T) {
	s := newTestStore(t)
	ws := repairFixture(t, s, model.TaskStatusCancelled, true)
	if err := repairApply(t, s); err != nil {
		t.Fatal(err)
	}
	first, err := s.GetWorkSession(context.Background(), ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := repairApply(t, s); err != nil {
		t.Fatal(err)
	}
	if first.Status != model.WorkSessionStatusCancelled || first.EndedAt == nil {
		t.Fatal("proven ended attempt remains active")
	}
	second, err := s.GetWorkSession(context.Background(), ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	a, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(second)
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("second migration changed persisted session history")
	}
}
func TestWorkSessionRepairRollback(t *testing.T) {
	s := newTestStore(t)
	ws := repairFixture(t, s, model.TaskStatusBlocked, true)
	if _, err := s.db.Exec(`CREATE TRIGGER refuse_repair BEFORE UPDATE OF status ON work_sessions BEGIN SELECT RAISE(ABORT,'repair refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := repairApply(t, s); err == nil {
		t.Fatal("repair failure changed data or schema stamp")
	}
	got, err := s.GetWorkSession(context.Background(), ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != model.WorkSessionStatusActive {
		t.Fatal("repair failure changed data or schema stamp")
	}
}

func TestWorkSessionRepairPreservesConflictingReferences(t *testing.T) {
	for _, kind := range []string{"live", "wrong_root", "malformed", "bare", "binding", "missing_binding", "bound_superseded", "precedence"} {
		t.Run(kind, func(t *testing.T) {
			s := newTestStore(t)
			ws := repairFixture(t, s, model.TaskStatusBlocked, true)
			switch kind {
			case "live":
				payload := fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, ws.ID)
				if _, err := s.db.Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,project_root) VALUES(?,?,?,'pending',?)`, "current", ws.TaskID, payload, s.projectRoot); err != nil {
					t.Fatal(err)
				}
			case "wrong_root":
				if _, err := s.db.Exec(`UPDATE task_queue SET project_root='/wrong-root'`); err != nil {
					t.Fatal(err)
				}
			case "malformed":
				if _, err := s.db.Exec(`UPDATE task_queue SET task_spec='not-json'`); err != nil {
					t.Fatal(err)
				}
			case "bare":
				if _, err := s.db.Exec(`UPDATE task_queue SET task_spec=?`, fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, ws.ID)); err != nil {
					t.Fatal(err)
				}
			case "missing_binding":
				if err := s.MergeWorkSessionMetadata(context.Background(), ws.ID, map[string]string{"lease_queue_row_id": "missing-current-acquisition"}); err != nil {
					t.Fatal(err)
				}
			case "binding":
				if _, err := s.db.Exec(`UPDATE task_queue SET task_spec='{}'`); err != nil {
					t.Fatal(err)
				}
				if err := s.MergeWorkSessionMetadata(context.Background(), ws.ID, map[string]string{"lease_queue_row_id": ws.ID}); err != nil {
					t.Fatal(err)
				}
			case "bound_superseded", "precedence":
				if err := s.MergeWorkSessionMetadata(context.Background(), ws.ID, map[string]string{"lease_execution_id": "old-execution"}); err != nil {
					t.Fatal(err)
				}
				if _, err := s.BeginWorkSession(context.Background(), model.BeginWorkSession{TaskID: ws.TaskID, AgentID: "new", RepoRoot: s.projectRoot, ExecutionSource: "daemon.redispatch", Metadata: map[string]string{"previous_work_session_id": ws.ID}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := repairApply(t, s); err != nil {
				t.Fatal(err)
			}
			got, err := s.GetWorkSession(context.Background(), ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "live", "wrong_root", "malformed", "missing_binding":
				if got.Status != model.WorkSessionStatusActive {
					t.Fatal("ambiguous row was closed")
				}
			case "bound_superseded", "precedence":
				if got.Status != model.WorkSessionStatusRevoked || got.Metadata["terminal_reason"] != "superseded" {
					t.Fatal("superseded terminal reason was lost")
				}
			default:
				if got.Status != model.WorkSessionStatusEnded {
					t.Fatal("proven ended attempt remains active")
				}
			}
		})
	}
}

func TestWorkSessionRepairContextDeadline(t *testing.T) {
	s := newTestStore(t)
	repairFixture(t, s, model.TaskStatusBlocked, true)
	observed, trace := observedSessionStore(t, s)
	if err := repairApply(t, observed); err != nil {
		t.Fatal(err)
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if len(trace.statements) == 0 || trace.unbounded {
		t.Fatal("repair context has no deadline")
	}
}

func TestWorkSessionRepairPreservesTerminalReceipts(t *testing.T) {
	for _, kind := range []string{"fresh", "delayed_audit", "equal"} {
		t.Run(kind, func(t *testing.T) {
			s := newTestStore(t)
			ws := repairFixture(t, s, model.TaskStatusCompleted, false)
			completed := ws.StartedAt.Add(-time.Hour)
			if kind == "equal" {
				completed = ws.StartedAt
			}
			if _, err := s.db.Exec(`UPDATE tasks SET completed_at=? WHERE id=?`, formatTime(completed), ws.TaskID); err != nil {
				t.Fatal(err)
			}
			if kind == "delayed_audit" {
				if _, err := s.db.Exec(`INSERT INTO task_status_log(id,task_id,from_status,to_status,changed_by,changed_at,reason) VALUES(?,?,'in_progress','completed','test',?,'late audit')`, ws.ID, ws.TaskID, formatTime(ws.StartedAt.Add(time.Hour))); err != nil {
					t.Fatal(err)
				}
			}
			before, err := s.GetWorkSession(context.Background(), ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err := repairApply(t, s); err != nil {
				t.Fatal(err)
			}
			after, err := s.GetWorkSession(context.Background(), ws.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				if kind == "delayed_audit" {
					t.Fatal("delayed audit closed fresh attempt")
				}
				t.Fatal("fresh attempt was closed from old task status")
			}
		})
	}
}

func captureRepairLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &output
}
func repairLogRecords(t *testing.T, output *bytes.Buffer) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(output.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	return records
}
func TestWorkSessionRepairQuiescencePredicate(t *testing.T) {
	for _, kind := range []string{"staged", "reopened", "pending", "live_lease", "expired", "null_expiry", "malformed_expiry", "empty_holder", "empty_root", "wrong_root", "unspecified_root", "null_terminal", "coarse_terminal", "replayed_terminal", "replayed_completion", "release", "orphan", "adhoc", "malformed_metadata", "malformed_timestamp"} {
		t.Run(kind, func(t *testing.T) {
			output := captureRepairLogs(t)
			s := newTestStore(t)
			ws := repairFixture(t, s, model.TaskStatusBlocked, false)
			switch kind {
			case "staged":
				if _, err := s.db.Exec(`UPDATE tasks SET status='escalated' WHERE id=?`, ws.TaskID); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.Exec(`UPDATE work_sessions SET execution_source='daemon.redispatch' WHERE id=?`, ws.ID); err != nil {
					t.Fatal(err)
				}
			case "reopened":
				task, err := s.GetTask(context.Background(), ws.TaskID)
				if err != nil {
					t.Fatal(err)
				}
				if _, err = s.UpdateTaskLifecycle(context.Background(), task.ID, sessionPatch(task, model.TaskStatusTodo)); err != nil {
					t.Fatal(err)
				}
			case "pending", "live_lease", "expired", "null_expiry", "malformed_expiry", "empty_holder", "empty_root", "wrong_root":
				status, root, owner := "pending", s.projectRoot, "holder"
				var expiry any = formatTime(time.Now().Add(time.Hour))
				if kind == "live_lease" || kind == "expired" || kind == "null_expiry" || kind == "malformed_expiry" || kind == "empty_holder" {
					status = "leased"
				}
				if kind == "expired" {
					expiry = formatTime(time.Now().Add(-time.Hour))
				}
				if kind == "null_expiry" {
					expiry = nil
				}
				if kind == "malformed_expiry" {
					expiry = "bad-expiry"
				}
				if kind == "empty_holder" {
					owner = ""
				}
				if kind == "empty_root" {
					root = ""
				}
				if kind == "wrong_root" {
					root = "/another-root"
				}
				if _, err := s.db.Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,project_root,leased_by,lease_expires_at) VALUES('reserve',?,'{}',?,?,?,?)`, ws.TaskID, status, root, owner, expiry); err != nil {
					t.Fatal(err)
				}
			case "unspecified_root":
				if _, err := s.db.Exec(`UPDATE work_sessions SET repo_root='' WHERE id=?`, ws.ID); err != nil {
					t.Fatal(err)
				}
			case "null_terminal", "coarse_terminal", "replayed_terminal":
				payload := fmt.Sprintf(`{"context":{"extra":{"work_session_id":%q}}}`, ws.ID)
				var terminal any
				if kind == "coarse_terminal" {
					terminal = ws.UpdatedAt.UTC().Format("2006-01-02 15:04:05")
				}
				if kind == "replayed_terminal" {
					terminal = formatTime(ws.StartedAt.Add(time.Hour))
					if _, err := s.db.Exec(`UPDATE work_sessions SET updated_at=? WHERE id=?`, formatTime(ws.StartedAt.Add(2*time.Hour)), ws.ID); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := s.db.Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,project_root,terminal_at) VALUES('old',?,?,'failed',?,?)`, ws.TaskID, payload, s.projectRoot, terminal); err != nil {
					t.Fatal(err)
				}
			case "replayed_completion":
				if _, err := s.db.Exec(`UPDATE tasks SET status='completed',completed_at=? WHERE id=?`, formatTime(ws.StartedAt.Add(time.Hour)), ws.TaskID); err != nil {
					t.Fatal(err)
				}
				if _, err := s.db.Exec(`UPDATE work_sessions SET updated_at=? WHERE id=?`, formatTime(ws.StartedAt.Add(2*time.Hour)), ws.ID); err != nil {
					t.Fatal(err)
				}
			case "release":
				if _, err := s.db.Exec(`UPDATE work_sessions SET task_id='' WHERE id=?`, ws.ID); err != nil {
					t.Fatal(err)
				}
			case "orphan":
				if _, err := s.db.Exec(`UPDATE work_sessions SET task_id='missing' WHERE id=?`, ws.ID); err != nil {
					t.Fatal(err)
				}
			case "adhoc":
				if _, err := s.db.Exec(`UPDATE work_sessions SET execution_source='daemon.run' WHERE id=?`, ws.ID); err != nil {
					t.Fatal(err)
				}
			case "malformed_metadata":
				if _, err := s.db.Exec(`UPDATE work_sessions SET metadata_json='broken' WHERE id=?`, ws.ID); err != nil {
					t.Fatal(err)
				}
			case "malformed_timestamp":
				if _, err := s.db.Exec(`UPDATE work_sessions SET updated_at='broken' WHERE id=?`, ws.ID); err != nil {
					t.Fatal(err)
				}
			}
			var before string
			if err := s.db.QueryRow(`SELECT status||metadata_json||updated_at FROM work_sessions WHERE id=?`, ws.ID).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := repairApply(t, s); err != nil {
				t.Fatal(err)
			}
			var after string
			if err := s.db.QueryRow(`SELECT status||metadata_json||updated_at FROM work_sessions WHERE id=?`, ws.ID).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if before != after {
				t.Fatal("queue absence or old terminal receipt closed a current reservation")
			}
			records := repairLogRecords(t, output)
			if len(records) != 1 || records[0]["active_scanned"] != float64(1) || records[0]["preserved_total"] != float64(1) || records[0]["closed_applied"] != float64(0) {
				t.Fatalf("repair active partition differs: %s", output.String())
			}
			wantReason := map[string]string{
				"staged": "reservation_or_unlinked", "reopened": "nonterminal_task", "pending": "nonterminal_queue",
				"live_lease": "live_lease", "expired": "nonterminal_queue", "null_expiry": "lease_state_unknown",
				"malformed_expiry": "lease_state_unknown", "empty_holder": "lease_state_unknown", "empty_root": "nonterminal_queue",
				"wrong_root": "root_or_backend_unknown", "unspecified_root": "root_or_backend_unknown",
				"null_terminal": "terminal_time_unknown", "coarse_terminal": "terminal_time_unknown", "replayed_terminal": "terminal_time_unknown",
				"replayed_completion": "reservation_or_unlinked", "release": "release_only", "orphan": "missing_task", "adhoc": "nonmanaged_source",
				"malformed_metadata": "malformed_metadata", "malformed_timestamp": "malformed_timestamp",
			}[kind]
			if !reflect.DeepEqual(records[0]["preserved_by_reason"], map[string]any{wantReason: float64(1)}) {
				t.Fatalf("repair preservation reason differs: %s", output.String())
			}
			if kind == "live_lease" && records[0]["live_lease"] != float64(1) {
				t.Fatalf("repair live lease observation differs: %s", output.String())
			}
		})
	}
}
func TestWorkSessionRepairSummaryAndLogs(t *testing.T) {
	output := captureRepairLogs(t)
	s := newTestStore(t)
	repairFixture(t, s, model.TaskStatusCompleted, false)
	repairFixture(t, s, model.TaskStatusBlocked, true)
	repairFixture(t, s, model.TaskStatusCancelled, true)
	old := repairFixture(t, s, model.TaskStatusEscalated, false)
	sessionBegin(t, s, old.TaskID, "daemon.redispatch")
	repairFixture(t, s, model.TaskStatusBlocked, false)
	pending := repairFixture(t, s, model.TaskStatusBlocked, false)
	if _, err := s.db.Exec(`INSERT INTO task_queue(id,task_id,task_spec,status,project_root) VALUES('pending',?,'{}','pending',?)`, pending.TaskID, s.projectRoot); err != nil {
		t.Fatal(err)
	}
	release := sessionBegin(t, s, sessionTask(t, s).ID, "daemon.enqueue")
	if _, err := s.db.Exec(`UPDATE work_sessions SET task_id='',release_id='release-only' WHERE id=?`, release.ID); err != nil {
		t.Fatal(err)
	}
	sessionBegin(t, s, "missing", "daemon.enqueue")
	if err := repairApply(t, s); err != nil {
		t.Fatal(err)
	}
	records := repairLogRecords(t, output)
	if len(records) != 1 {
		t.Fatalf("repair diagnostics missing or invalid: %s", output.String())
	}
	record := records[0]
	if record["active_scanned"] != float64(9) || record["closed_applied"] != float64(4) || record["preserved_total"] != float64(5) {
		t.Fatalf("repair active partition differs: %s", output.String())
	}
	want := map[string]any{"reservation_or_unlinked": float64(2), "nonterminal_queue": float64(1), "release_only": float64(1), "missing_task": float64(1)}
	if !reflect.DeepEqual(record["preserved_by_reason"], want) {
		t.Fatalf("repair preservation reason counts differ: %s", output.String())
	}
	if record["level"] != "WARN" || record["msg"] != "work-session migration repair summary" || record["phase"] != "step_applied_commit_pending" || record["migration_from"] != float64(53) || record["migration_to"] != float64(54) || record["repo_root"] != s.projectRoot {
		t.Fatalf("repair diagnostics missing or invalid: %s", output.String())
	}
	if !reflect.DeepEqual(record["closed_by_reason"], map[string]any{"completion_receipt": float64(1), "terminal_reference": float64(2), "superseded": float64(1)}) ||
		!reflect.DeepEqual(record["terminal_status_counts"], map[string]any{"ended": float64(2), "cancelled": float64(1), "abandoned": float64(1)}) {
		t.Fatalf("repair closing reason counts differ: %s", output.String())
	}
	t.Logf("representative migration log: %s", strings.TrimSpace(output.String()))
	output.Reset()
	if err := repairApply(t, s); err != nil {
		t.Fatal(err)
	}
	records = repairLogRecords(t, output)
	if len(records) != 1 || records[0]["active_scanned"] != float64(5) || records[0]["closed_applied"] != float64(0) || records[0]["preserved_total"] != float64(5) {
		t.Fatalf("second repair summary differs: %s", output.String())
	}
}

func TestWorkSessionRepairExpectedPreservationAndSamples(t *testing.T) {
	output := captureRepairLogs(t)
	s := newTestStore(t)
	for i := 0; i < 12; i++ {
		sessionBegin(t, s, sessionTask(t, s).ID, "daemon.run")
	}
	if err := repairApply(t, s); err != nil {
		t.Fatal(err)
	}
	records := repairLogRecords(t, output)
	if len(records) != 1 || records[0]["level"] != "INFO" || records[0]["active_scanned"] != float64(12) || records[0]["preserved_total"] != float64(12) {
		t.Fatalf("expected preservation summary differs: %s", output.String())
	}
	ids := records[0]["sample_session_ids"].(map[string]any)["nonmanaged_source"].([]any)
	if len(ids) != 10 || !reflect.DeepEqual(records[0]["truncated_samples"], map[string]any{"nonmanaged_source": float64(2)}) {
		t.Fatalf("repair diagnostic sample bound differs: %s", output.String())
	}
	for i := 1; i < len(ids); i++ {
		if ids[i-1].(string) > ids[i].(string) {
			t.Fatalf("repair diagnostic samples are not sorted: %s", output.String())
		}
	}
}

func TestWorkSessionRepairFailureDiagnostic(t *testing.T) {
	output := captureRepairLogs(t)
	s := newTestStore(t)
	ws := repairFixture(t, s, model.TaskStatusCompleted, false)
	if _, err := s.db.Exec(`CREATE TRIGGER refuse_repair BEFORE UPDATE OF status ON work_sessions BEGIN SELECT RAISE(ABORT,'repair refused'); END`); err != nil {
		t.Fatal(err)
	}
	if err := repairApply(t, s); err == nil || !strings.Contains(err.Error(), "repair refused") {
		t.Fatalf("repair failure was not propagated: %v", err)
	}
	after, err := s.GetWorkSession(context.Background(), ws.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Status != model.WorkSessionStatusActive {
		t.Fatal("failed migration committed session closure")
	}
	records := repairLogRecords(t, output)
	if len(records) != 1 || records[0]["level"] != "WARN" || records[0]["phase"] != "step_failed" || records[0]["closed_applied"] != float64(0) || records[0]["error"] == nil {
		t.Fatalf("failed migration diagnostic claimed success: %s", output.String())
	}
}

func TestWorkSessionRepairEmptyAndRootSummaries(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		output := captureRepairLogs(t)
		s := newTestStore(t)
		if err := repairApply(t, s); err != nil {
			t.Fatal(err)
		}
		records := repairLogRecords(t, output)
		if len(records) != 1 || records[0]["level"] != "INFO" || records[0]["repo_root"] != "" || records[0]["active_scanned"] != float64(0) || records[0]["closed_applied"] != float64(0) || records[0]["preserved_total"] != float64(0) {
			t.Fatalf("empty repair summary differs: %s", output.String())
		}
	})
	t.Run("roots", func(t *testing.T) {
		output := captureRepairLogs(t)
		s := newTestStore(t)
		repairFixture(t, s, model.TaskStatusCompleted, false)
		preserved := repairFixture(t, s, model.TaskStatusBlocked, false)
		otherRoot := t.TempDir()
		if _, err := s.db.Exec(`UPDATE work_sessions SET repo_root=? WHERE id=?`, otherRoot, preserved.ID); err != nil {
			t.Fatal(err)
		}
		if err := repairApply(t, s); err != nil {
			t.Fatal(err)
		}
		records := repairLogRecords(t, output)
		if len(records) != 2 {
			t.Fatalf("repair root partition differs: %s", output.String())
		}
		for _, record := range records {
			closed, kept, level := float64(1), float64(0), "INFO"
			if record["repo_root"] == otherRoot {
				closed, kept, level = 0, 1, "WARN"
			} else if record["repo_root"] != s.projectRoot {
				t.Fatalf("repair used opener root: %s", output.String())
			}
			if record["active_scanned"] != float64(1) || record["closed_applied"] != closed || record["preserved_total"] != kept || record["level"] != level {
				t.Fatalf("repair root partition differs: %s", output.String())
			}
		}
	})
}
