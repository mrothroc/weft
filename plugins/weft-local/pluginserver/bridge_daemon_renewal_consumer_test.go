package pluginserver

import (
	"encoding/json"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"
)

func TestHolderExtraRenewalBeforeAllocationIsLegal(t *testing.T) {
	t.Parallel()
	for _, end := range []string{"loss", "decline", "terminal"} {
		t.Run(end, func(t *testing.T) {
			store, root := newEscalateCrashStore(t)
			b := newEscalateCrashBackend(t, store, root)
			raw, _ := json.Marshal(daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "holder", Labels: map[string]string{worker.ProjectRootLabel: root}}})
			if _, err := b.handleRegister(t.Context(), raw); err != nil {
				t.Fatal(err)
			}
			clock := &renewalClock{now: time.Now().UTC()}
			if err := b.ownerLeaser().ConfigureLeaseClock(5*time.Second, clock.read); err != nil {
				t.Fatal(err)
			}
			proj, err := service.NewProjectService(store).Create(t.Context(), model.CreateProject{Name: "extra renewal"})
			if err != nil {
				t.Fatal(err)
			}
			task, err := b.snapshotBinding().taskSvc.Create(t.Context(), model.CreateTask{ProjectID: proj.ID, Title: "holder", Status: "todo"})
			if err != nil {
				t.Fatal(err)
			}
			if err = b.ownerLeaser().Enqueue(t.Context(), sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, ProjectRoot: root, RawPayload: []byte(`{"required_engine":"engine"}`)}); err != nil {
				t.Fatal(err)
			}
			issued, err := b.handleLease(t.Context(), redispatchRaceJSON(t, coreproto.WorkerLeaseParams{ProcessDrainVersion: 1, ProcessHost: processRecoveryFixtureHost(t), RunContractVersion: 1}))
			if err != nil {
				t.Fatal(err)
			}
			var lease coreproto.WorkerLeaseResult
			if err = json.Unmarshal(issued, &lease); err != nil {
				t.Fatal(err)
			}
			ref := executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration}
			binding := coreproto.WorkerExecutionBinding{ExecutionID: lease.ExecutionID, Lease: &ref}
			request, _ := json.Marshal(binding)
			clock.advance(2 * time.Second)
			for range 2 {
				reply, err := b.handleRenew(t.Context(), request)
				if err != nil {
					t.Fatal("extra holder renewal before allocation refused:", err)
				}
				var ack worker.LeaseRenewal
				if err = json.Unmarshal(reply, &ack); err != nil || ack.Lease != ref || !ack.ServerTime.Equal(clock.read()) || !ack.ExpiresAt.Equal(clock.read().Add(5*time.Second)) {
					t.Fatal("holder renewal failed to re-anchor now+TTL")
				}
			}
			switch end {
			case "loss":
				p, _ := json.Marshal(coreproto.WorkerLeaseLostParams{Loss: executor.LeaseLoss{ExecutionID: lease.ExecutionID, TaskID: task.ID, Lease: ref, Reason: executor.LeaseLossCancelled}})
				_, err = b.handleLeaseLost(t.Context(), p)
			case "decline":
				before, getErr := store.GetTask(t.Context(), task.ID)
				if getErr != nil {
					t.Fatal(getErr)
				}
				_, err = b.handleDecline(t.Context(), request)
				after, getErr := store.GetTask(t.Context(), task.ID)
				if getErr != nil {
					t.Fatal(getErr)
				}
				if before.Status != after.Status || before.ClaimedBy != after.ClaimedBy || before.LockedBy != after.LockedBy || !before.UpdatedAt.Equal(after.UpdatedAt) {
					t.Fatal("decline changed task state")
				}
				var terminalAt any
				var queueStatus string
				if getErr = store.DB().QueryRow(`SELECT status,terminal_at FROM task_queue WHERE id=?`, ref.Token).Scan(&queueStatus, &terminalAt); getErr != nil {
					t.Fatal(getErr)
				}
				if queueStatus != "leased" || terminalAt != nil {
					t.Fatal("decline changed terminal bookkeeping")
				}
			case "terminal":
				p, _ := json.Marshal(daemonproto.LeaseTokenParams{WorkerExecutionBinding: binding, LeaseToken: ref.Token})
				_, err = b.handleAck(t.Context(), p)
				if err == nil {
					p, _ = json.Marshal(coreproto.WorkerCompleteParams{WorkerExecutionBinding: binding, LeaseToken: ref.Token})
					_, err = b.handleComplete(t.Context(), p)
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = b.handleRenew(t.Context(), request); err == nil {
				t.Fatal("renewal admitted after loss, decline or terminal")
			}
		})
	}
}
