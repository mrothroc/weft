package sqlite

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestHistoricalPendingEffectCustody(t *testing.T) {
	for _, history := range []string{"missing_history", "exact_session", "unreadable_session"} {
		t.Run(history, func(t *testing.T) {
			// The store canonicalizes the queue root and the history match is
			// exact, so the session must carry the resolved spelling; on macOS
			// t.TempDir() is under the /var alias of /private/var.
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(root, "queue.db")
			s, err := New(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			ctx := t.Context()
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", root, []string{"engine"})
			input := runQueueInput()
			input.TaskID = sessionTask(t, s).ID
			input.ProjectRoot = root
			if err := l.Enqueue(ctx, input); err != nil {
				t.Fatal(err)
			}
			grant, err := l.LeaseTask(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if history != "missing_history" {
				session, err := s.BeginWorkSession(ctx, model.BeginWorkSession{AgentID: "holder", TaskID: input.TaskID, RepoRoot: root, ExecutionSource: "daemon.worker", Metadata: map[string]string{
					"lease_queue_row_id": grant.RowID, "lease_id": worker.LeaseID(grant.Run.Lease),
					"lease_generation": grant.LeaseGeneration, "lease_worker_id": "holder", "lease_root": root,
					"run_id": grant.Run.RunID, "run_attempt": strconv.FormatUint(grant.Run.Attempt, 10),
				}})
				if err != nil {
					t.Fatal(err)
				}
				if history == "unreadable_session" {
					if _, err := s.DB().Exec("UPDATE work_sessions SET metadata_json='{' WHERE id=?", session.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			if _, err := s.DB().Exec(`UPDATE task_queue SET status='pending',lease_generation=lease_generation+1,
    lease_expires_at=NULL WHERE id=?`, grant.RowID); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := New(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reopened.Close() }()
			l = NewSQLiteTaskLeaserWithProjectRoot(reopened.DB(), "replacement", root, []string{"engine"})
			for range 2 {
				if next, err := l.LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) {
					t.Fatalf("historical attempt granted again: %v", err)
				}
			}
			var state, reason string
			var captured sql.NullString
			if err := reopened.DB().QueryRow(`SELECT external_effect_recovery_state,COALESCE(external_effect_recovery_reason,''),
    external_effect_recovery_grant FROM task_queue WHERE id=?`, grant.RowID).Scan(&state, &reason, &captured); err != nil {
				t.Fatal(err)
			}
			if state != "held" || reason != "runtime_origin_unverified" {
				t.Fatalf("historical pending custody = %s, %s, want held, runtime_origin_unverified", state, reason)
			}
			if exact := history == "exact_session"; captured.Valid != exact {
				t.Fatalf("historical grant correlation recorded=%t, want %t", captured.Valid, exact)
			}
			if captured.Valid {
				var original effectRetiredGrant
				if err := json.Unmarshal([]byte(captured.String), &original); err != nil {
					t.Fatal(err)
				}
				if strconv.FormatInt(original.Generation, 10) != grant.LeaseGeneration || original.Expiry != "" || original.RunID != grant.Run.RunID {
					t.Fatal("custody guessed or changed original identity or expiry")
				}
			}
			entries, err := reopened.ListStatusTransitions(ctx, storage.StatusLogFilter{TaskID: input.TaskID})
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, entry := range entries {
				if entry.Reason == "external-effect recovery: runtime_origin_unverified" {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("historical hold history entries = %d, want 1", count)
			}
		})
	}
}

func TestExactRetiredLaunchClassifiesEffectHold(t *testing.T) {
	for _, phase := range []string{"launch_pending", "running", "not_started"} {
		t.Run(phase, func(t *testing.T) {
			s := newTestStore(t)
			ctx := t.Context()
			l := NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "holder", s.projectRoot, []string{"engine"})
			if err := l.ConfigureProcessDrainPolicy("local", 1); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			if err := l.ConfigureLeaseClock(time.Minute, func() time.Time { return now }); err != nil {
				t.Fatal(err)
			}
			input := runQueueInput()
			input.TaskID = sessionTask(t, s).ID
			input.ProjectRoot = s.projectRoot
			if err := l.Enqueue(ctx, input); err != nil {
				t.Fatal(err)
			}
			host := recoveryTestHost()
			grant, err := l.LeaseTask(WithProcessRecoverySelection(ctx, host))
			if err != nil {
				t.Fatal(err)
			}
			binding := executor.LeaseBinding{TaskID: grant.TaskID, ExecutionID: "execution", Lease: grant.Run.Lease, Run: grant.Run}
			h := storage.ProcessHold{QueueID: grant.RowID, WorkerID: "holder", Root: s.projectRoot}
			p := daemonproto.WorkerProcessRecordParams{Version: 1, Host: host, Binding: binding,
				Record: daemonproto.ProcessLaunchRecord{Nonce: "launch", Phase: "launch_pending"}}
			recoveryTestRecord(t, s, h, p)
			want := "runtime_locator_missing"
			switch phase {
			case "running":
				p.Record.Phase = phase
				leader := execproc.ProcessIdentity{PID: 42, Group: 42, Birth: "birth", Nonce: "launch"}
				p.Record.Evidence = &execproc.ProcessEvidence{Nonce: "launch", Leader: leader, Owned: []execproc.ProcessIdentity{leader}}
				recoveryTestRecord(t, s, h, p)
				want = "engine_launch_recorded"
			case "not_started":
				count := uint64(0)
				p.Record = daemonproto.ProcessLaunchRecord{Nonce: "launch", Phase: "finished", Uncertainty: "none", OutageCount: &count,
					Evidence: &execproc.ProcessEvidence{Nonce: "launch", NotStarted: true, DrainKnown: true}}
				recoveryTestRecord(t, s, h, p)
			}
			now = now.Add(time.Minute)
			if next, err := l.LeaseTask(ctx); next != nil || !errors.Is(err, ErrQueueEmpty) {
				t.Fatalf("expired attempt granted again: %v", err)
			}
			var state, reason string
			if err := s.DB().QueryRow(`SELECT external_effect_recovery_state,external_effect_recovery_reason FROM task_queue WHERE id=?`,
				grant.RowID).Scan(&state, &reason); err != nil {
				t.Fatal(err)
			}
			if state != "held" || reason != want {
				t.Fatalf("expired launch custody = %s, %s, want held, %s", state, reason, want)
			}
			var expiry string
			if err := s.DB().QueryRow(`SELECT json_extract(external_effect_recovery_grant,'$.Expiry') FROM task_queue WHERE id=?`, grant.RowID).Scan(&expiry); err != nil || expiry != timefmt.Format(now) {
				t.Fatalf("original expiry missing: %v", err)
			}
		})
	}
}
