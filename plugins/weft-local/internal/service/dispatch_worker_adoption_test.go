package service

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestDispatchTransferredSessionRequiresExactQueuedGrant(t *testing.T) {
	for _, variant := range []string{"no_grant", "wrong_run", "wrong_generation", "wrong_owner", "ambiguous_payload", "valid", "symlink_root"} {
		t.Run(variant, func(t *testing.T) {
			_, s := newPluginTestTaskService(t)
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			admissionRoot := root
			if variant == "symlink_root" {
				admissionRoot = filepath.Join(t.TempDir(), "checkout")
				if err := os.Symlink(root, admissionRoot); err != nil {
					t.Fatal(err)
				}
			}
			task, err := s.CreateTask(t.Context(), model.CreateTask{ProjectID: createProjectForPluginTasks(t, s), Title: "adoption"})
			if err != nil {
				t.Fatal(err)
			}
			leaser := sqlite.NewSQLiteTaskLeaserWithProjectRoot(s.DB(), "worker", root, []string{"codex", "engine"})
			ns, err := leaser.DedupNamespaceID(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			r, err := s.ReserveDispatchSession(t.Context(), daemonproto.WorkSessionReserveParams{Version: 1, PreparationID: "adoption-preparation", ExpectedProviderNamespace: ns, Begin: daemonproto.DispatchSessionBegin{TaskID: task.ID, RepoRoot: admissionRoot, AgentID: "daemon", ExecutionSource: "enqueue", Metadata: map[string]string{}}})
			if err != nil {
				t.Fatal(err)
			}
			run := poolidentity.Admission()
			// Seed the accepted boundary independently; real guarded acceptance is tested
			// by its own transaction tests, rather than borrowed as an adoption guard.
			if _, err = s.DB().Exec(`UPDATE dispatch_session_reservations SET state='transferred',run_id=? WHERE preparation_id=?`, run.RunID, r.PreparationID); err != nil {
				t.Fatal(err)
			}
			payload, err := json.Marshal(map[string]any{"required_engine": "codex", "context": map[string]any{"extra": map[string]any{"work_session_id": r.SessionID}}})
			if err != nil {
				t.Fatal(err)
			}
			if err = leaser.Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: run, TaskID: task.ID, ProjectRoot: admissionRoot, RawPayload: payload}); err != nil {
				t.Fatal(err)
			}
			grant, err := leaser.LeaseTask(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			metadata := map[string]string{"run_id": run.RunID, "run_attempt": fmt.Sprint(grant.Run.Attempt), "lease_execution_id": "execution", "lease_worker_id": "worker", "lease_root": root, "lease_queue_row_id": grant.RowID, "lease_generation": grant.LeaseGeneration, "lease_id": worker.LeaseID(executor.LeaseRef{Token: grant.LeaseToken, Generation: grant.LeaseGeneration})}
			switch variant {
			case "no_grant":
				if _, err = s.DB().Exec(`UPDATE task_queue SET status='pending' WHERE id=?`, grant.RowID); err != nil {
					t.Fatal(err)
				}
			case "wrong_run":
				metadata["run_id"] = "foreign-run"
			case "wrong_generation":
				metadata["lease_generation"] = "99"
			case "wrong_owner":
				metadata["lease_worker_id"] = "foreign-worker"
			case "ambiguous_payload":
				ambiguous := fmt.Sprintf(`{"required_engine":"codex","context":{},"context":{"extra":{"work_session_id":%q}}}`, r.SessionID)
				if _, err = s.DB().Exec(`UPDATE task_queue SET task_spec=? WHERE id=?`, ambiguous, grant.RowID); err != nil {
					t.Fatal(err)
				}
			}
			err = s.WithTx(t.Context(), func(tx storage.Store) error {
				_, e := BindWorkSessionExecution(t.Context(), tx, r.SessionID, task.ID, root, metadata)
				return e
			})
			valid := variant == "valid" || variant == "symlink_root"
			if valid {
				if err != nil {
					t.Fatalf("exact grant refused: %v", err)
				}
			} else if err == nil {
				t.Fatalf("%s adopted transferred session without exact grant", variant)
			}
			ws, e := s.GetWorkSession(t.Context(), r.SessionID)
			if e != nil {
				t.Fatal(e)
			}
			if !valid && ws.Metadata["lease_execution_id"] != "" {
				t.Fatal("refused grant changed session metadata")
			}
		})
	}
}
