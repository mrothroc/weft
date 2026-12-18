package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestProviderAdmissionKeyAcquisition(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(map[int]string{1: "v1", 2: "v2"}[version], func(t *testing.T) {
			store, root := newEscalateCrashStore(t)
			b := newEscalateCrashBackend(t, store, root)
			project, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "binding project"})
			if err != nil {
				t.Fatal(err)
			}
			task, err := b.snapshotBinding().taskSvc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "binding task"})
			if err != nil {
				t.Fatal(err)
			}
			input := sqlite.QueueTaskRecord{TaskID: task.ID, ProjectRoot: root, AdmissionKey: "opaque-accepted-key", Run: poolidentity.Admission(), RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}
			if err := b.ownerLeaser().Enqueue(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			raw, err := b.handleLease(t.Context(), redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: version}))
			if err != nil {
				t.Fatalf("grant v%d: %v", version, err)
			}
			lease, err := coreproto.DecodeWorkerLease(raw)
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(lease.Run)
			if err != nil {
				t.Fatal(err)
			}
			var fields map[string]json.RawMessage
			if err = json.Unmarshal(data, &fields); err != nil {
				t.Fatal(err)
			}
			var key string
			if v, ok := fields["provider_admission_key"]; ok {
				if err = json.Unmarshal(v, &key); err != nil {
					t.Fatal(err)
				}
			}
			if (version == 2 && key != input.AdmissionKey) || (version == 1 && key != "") {
				t.Fatalf("binding did not copy negotiated accepted key: v%d key=%q", version, key)
			}
			var storedVersion int
			if err = store.DB().QueryRow(`SELECT grant_run_contract_version FROM task_queue WHERE run_id=?`, input.Run.RunID).Scan(&storedVersion); err != nil || storedVersion != version {
				t.Fatalf("acquisition representation not recorded: %d %v", storedVersion, err)
			}
			ctx := executor.WithLeaseBinding(t.Context(), executor.LeaseBinding{Run: lease.Run, ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: lease.Run.Lease})
			echo := coreproto.BindingFromContext(ctx)
			params, err := json.Marshal(daemonproto.LeaseTokenParams{WorkerExecutionBinding: echo, LeaseToken: lease.LeaseToken})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = b.handleAck(ctx, params); err != nil {
				t.Fatal("ack rejected captured representation", err)
			}
			if !b.executions[lease.ExecutionID].binding.Run.Equal(lease.Run) {
				t.Fatal("response differs from immutable capture")
			}
			renewal, err := json.Marshal(echo)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = b.handleRenew(context.Background(), renewal); err != nil {
				t.Fatal("renewal rejected negotiated representation", err)
			}
			if version == 2 {
				wrong := lease.Run
				wrong.ProviderAdmissionKey = "wrong-key"
				bad := echo
				bad.Run = &wrong
				raw, err := json.Marshal(bad)
				if err != nil {
					t.Fatal(err)
				}
				var before, after string
				if err = store.DB().QueryRow(`SELECT lease_expires_at FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&before); err != nil {
					t.Fatal(err)
				}
				_, err = b.handleRenew(t.Context(), raw)
				var wire *transport.ProtocolError
				if !errors.As(err, &wire) || wire.Code != coreproto.CodeLeaseLost {
					t.Fatal("mismatched key echo was not fenced", err)
				}
				if err = store.DB().QueryRow(`SELECT lease_expires_at FROM task_queue WHERE id=?`, lease.LeaseToken).Scan(&after); err != nil || before != after {
					t.Fatal("mismatched echo renewed grant", err)
				}
			}
			failed, err := json.Marshal(coreproto.WorkerFailParams{WorkerExecutionBinding: echo, LeaseToken: lease.LeaseToken, Reason: "fixture stop"})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = b.handleFail(t.Context(), failed); err != nil {
				t.Fatal("terminal rejected negotiated representation", err)
			}
			loss, err := json.Marshal(coreproto.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: lease.ExecutionID, TaskID: lease.TaskID, Lease: lease.Run.Lease, Reason: executor.LeaseLossHeartbeatRefused, ObservedAt: time.Now().UTC()}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = b.handleLeaseLost(t.Context(), loss); err != nil {
				t.Fatal("loss echo rejected negotiated representation", err)
			}

		})
	}
}

func TestProviderAdmissionKeyRestartRecovery(t *testing.T) {
	t.Parallel()
	for _, version := range []int{0, 1, 2} {
		t.Run(map[int]string{0: "pre-upgrade", 1: "v1", 2: "v2"}[version], func(t *testing.T) {
			f := newPreparationFixture(t)
			identity := worker.WorkerIdentity{WorkerID: "binding-restart-worker", Engines: []string{"engine"}, Labels: map[string]string{worker.ProjectRootLabel: f.root}}
			registration, err := json.Marshal(daemonproto.WorkerRegisterParams{Identity: identity})
			if err != nil {
				t.Fatal(err)
			}
			if _, err = f.b.handleRegister(t.Context(), registration); err != nil {
				t.Fatal(err)
			}
			f.enqueue(t, f.task, true)
			requestVersion := version
			if requestVersion == 0 {
				requestVersion = 1
			}
			params := redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: requestVersion})
			raw, err := f.b.handleLease(t.Context(), params)
			if err != nil {
				t.Fatal(err)
			}
			lease, err := coreproto.DecodeWorkerLease(raw)
			if err != nil {
				t.Fatal(err)
			}
			if version == 0 {
				if _, err = f.store.DB().Exec(`UPDATE task_queue SET grant_run_contract_version=NULL WHERE id=?`, lease.LeaseToken); err != nil {
					t.Fatal(err)
				}
			}
			cp := executor.BuildGateCheckpoint(executor.GateCheckpointParams{TaskID: lease.TaskID, LeaseToken: lease.LeaseToken, LeaseGeneration: lease.LeaseGeneration, ExecutionID: lease.ExecutionID, WorkspacePath: t.TempDir(), GateNames: []string{"inspect"}})
			if err = sqlite.NewSQLiteCheckpointStore(f.store.DB()).SaveCheckpoint(t.Context(), cp); err != nil {
				t.Fatal(err)
			}
			plugin, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root))
			if err != nil {
				t.Fatal(err)
			}
			after, err := newTestDaemonWorkerBackend(plugin)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = after.handleRegister(t.Context(), registration); err != nil {
				t.Fatal(err)
			}
			resolve, err := json.Marshal(daemonproto.WorkerResolveRunBindingParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 2, ExecutionID: lease.ExecutionID, Lease: lease.Run.Lease})
			if err != nil {
				t.Fatal(err)
			}
			saved, err := after.handleResolveRunBinding(t.Context(), resolve)
			if err != nil {
				t.Fatal(err)
			}
			result, err := daemonproto.DecodeWorkerResolveRunBindingResult(saved, lease.Run.Lease)
			if err != nil || !result.Run.Equal(lease.Run) || result.RunContractVersion != requestVersion {
				t.Fatal("restart changed recorded binding", err)
			}
			echo := preparationBinding(t.Context(), lease)
			raw, err = json.Marshal(echo)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = after.handleRenew(t.Context(), raw); err != nil {
				t.Fatal("saved-grant recovery representation mismatch", err)
			}
			if !after.executions[lease.ExecutionID].binding.Run.Equal(lease.Run) {
				t.Fatal("saved grant was enriched during capture")
			}
			if version == 2 {
				old, err := json.Marshal(daemonproto.WorkerResolveRunBindingParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1, ExecutionID: lease.ExecutionID, Lease: lease.Run.Lease})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = after.handleResolveRunBinding(t.Context(), old); err == nil {
					t.Fatal("v2 saved binding emitted to v1 requester")
				}
			}
		})
	}
}
func TestProviderAdmissionKeyUncertainGrant(t *testing.T) {
	t.Parallel()
	for _, version := range []int{1, 2} {
		t.Run(map[int]string{1: "v1", 2: "v2"}[version], func(t *testing.T) {
			f := newPreparationFixture(t)
			f.enqueue(t, f.task, true)
			f.b.store = &uncertainAcquisitionStore{Store: f.store, committed: true, failures: 1}
			params := redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: version})
			_, err := f.b.handleLease(t.Context(), params)
			requireAcquisitionOutcome(t, err, "unknown", "commit")
			pending := f.b.uncertainLease
			if pending == nil {
				t.Fatal("unknown grant was not retained")
			}
			before := append([]byte(nil), pending.result...)
			if version == 2 {
				if _, err = f.b.handleLease(t.Context(), redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1})); err == nil {
					t.Fatal("v2 uncertain result emitted to old peer")
				}
			}
			raw, err := f.b.handleLease(t.Context(), params)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != string(before) {
				t.Fatal("uncertain recovery rebuilt response representation")
			}
			lease, err := coreproto.DecodeWorkerLease(raw)
			if err != nil || !lease.Run.Equal(pending.record.Run) {
				t.Fatal("uncertain recovery changed binding", err)
			}
		})
	}
}
