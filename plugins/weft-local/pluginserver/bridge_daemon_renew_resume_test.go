package pluginserver

import (
	"encoding/json"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestResumeRebindAfterPluginRestart(t *testing.T) {
	t.Parallel()
	for _, refusal := range []string{"healthy", "sessionless", "generation", "identity", "root", "expiry", "status", "missing_checkpoint"} {
		t.Run(refusal, func(t *testing.T) {
			store, root := newEscalateCrashStore(t)
			before := newEscalateCrashBackend(t, store, root)
			identity := worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "resume-worker", Labels: map[string]string{worker.ProjectRootLabel: root}}
			raw, _ := json.Marshal(daemonproto.WorkerRegisterParams{Identity: identity})
			if _, err := before.handleRegister(t.Context(), raw); err != nil {
				t.Fatal(err)
			}
			if err := before.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: "resume-task", ProjectRoot: root, RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
				t.Fatal(err)
			}
			issued, err := before.handleLease(t.Context(), redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1}))
			if err != nil {
				t.Fatal(err)
			}
			var lease coreproto.WorkerLeaseResult
			if err = json.Unmarshal(issued, &lease); err != nil {
				t.Fatal(err)
			}
			cp := executor.GateCheckpoint{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, ExecutionID: lease.ExecutionID, WorkspacePath: t.TempDir(), CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(time.Hour), GateNames: []string{"inspect"}}
			checkpoints := sqlite.NewSQLiteCheckpointStore(store.DB())
			if err = checkpoints.SaveCheckpoint(t.Context(), cp); err != nil {
				t.Fatal(err)
			}
			switch refusal {
			case "generation":
				_, err = store.DB().Exec(`UPDATE task_queue SET lease_generation=lease_generation+1 WHERE id=?`, lease.LeaseToken)
			case "identity":
				_, err = store.DB().Exec(`UPDATE task_queue SET leased_by='foreign' WHERE id=?`, lease.LeaseToken)
			case "root":
				_, err = store.DB().Exec(`UPDATE task_queue SET project_root='foreign' WHERE id=?`, lease.LeaseToken)
			case "expiry":
				_, err = store.DB().Exec(`UPDATE task_queue SET lease_expires_at=datetime('now','-1 minute') WHERE id=?`, lease.LeaseToken)
			case "status":
				_, err = store.DB().Exec(`UPDATE task_queue SET status='completed' WHERE id=?`, lease.LeaseToken)
			case "missing_checkpoint":
				err = checkpoints.DeleteCheckpoint(t.Context(), cp.TaskID)
			}
			if err != nil {
				t.Fatal(err)
			}
			var priorExpiry string
			if err = store.DB().QueryRow(`SELECT lease_expires_at FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&priorExpiry); err != nil {
				t.Fatal(err)
			}
			plugin, err := weftlocal.New("", weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
			if err != nil {
				t.Fatal(err)
			}
			after := NewRegistry()
			RegisterDaemonWorkerHandlers(after, plugin)
			if _, err = after.HandleRequest(t.Context(), "register", daemonproto.ComponentDaemon, daemonproto.MethodWorkerRegister, raw); err != nil {
				t.Fatal(err)
			}
			var unrelated string
			if refusal == "sessionless" {
				ws, err := store.BeginWorkSession(t.Context(), model.BeginWorkSession{AgentID: "other", TaskID: cp.TaskID, RepoRoot: root, ExecutionSource: "daemon"})
				if err != nil {
					t.Fatal(err)
				}
				unrelated = ws.ID
			}
			ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
			request, _ := json.Marshal(coreproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &ref})
			reply, err := after.HandleRequest(t.Context(), "resume", daemonproto.ComponentDaemon, "worker_renew", request)
			if refusal != "healthy" && refusal != "sessionless" {
				if err == nil {
					t.Fatal("invalid durable authority admitted resume")
				}
				var expiry string
				if queryErr := store.DB().QueryRow(`SELECT lease_expires_at FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&expiry); queryErr != nil || expiry != priorExpiry {
					t.Fatal("refused resume changed authority")
				}
				if refusal != "missing_checkpoint" {
					retained, loadErr := checkpoints.LoadCheckpoint(t.Context(), cp.TaskID)
					if loadErr != nil || retained.ExecutionID != cp.ExecutionID || retained.LeaseGeneration != cp.LeaseGeneration {
						t.Fatal("resume refusal destroyed recovery")
					}
				}
				return
			}
			if err != nil {
				t.Fatal("durable authority failed to rebind after plugin restart: ", err)
			}
			var ack worker.LeaseRenewal
			if err = json.Unmarshal(reply, &ack); err != nil || ack.Lease != ref || !ack.ExpiresAt.After(ack.ServerTime) {
				t.Fatal("resume did not return matching finite authority")
			}
			if _, err = after.HandleRequest(t.Context(), "repeat", daemonproto.ComponentDaemon, "worker_renew", request); err != nil {
				t.Fatal("same rebind not idempotent: ", err)
			}
			heartbeat, err := after.HandleRequest(t.Context(), "heartbeat", daemonproto.ComponentDaemon, daemonproto.MethodWorkerHeartbeat, nil)
			var pulse worker.HeartbeatResponse
			if err != nil || json.Unmarshal(heartbeat, &pulse) != nil || !pulse.OK || len(pulse.LostLeases) != 0 {
				t.Fatal("rebound execution lost heartbeat authority")
			}
			if refusal == "sessionless" {
				raw, _ := json.Marshal(coreproto.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: ref, Reason: executor.LeaseLossCancelled}})
				if _, err = after.HandleRequest(t.Context(), "loss", daemonproto.ComponentDaemon, coreproto.MethodWorkerLeaseLost, raw); err != nil {
					t.Fatal(err)
				}
				ws, err := store.GetWorkSession(t.Context(), unrelated)
				if err != nil || ws.Status != model.WorkSessionStatusActive {
					t.Fatal("sessionless rebind closed unrelated session")
				}
			}
		})
	}
}
