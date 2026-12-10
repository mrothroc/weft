package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/testutil/poolidentity"

	"wefthq.dev/weft/core/executor"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestHeartbeatCompletionSnapshotDoesNotInventLoss(t *testing.T) {
	t.Parallel()
	store, root := newEscalateCrashStore(t)
	b := newEscalateCrashBackend(t, store, root)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	project, err := service.NewProjectService(store).Create(ctx, model.CreateProject{Name: "heartbeat settlement"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := b.ownerTaskSvc().Create(ctx, model.CreateTask{ProjectID: project.ID, Title: "healthy", Status: string(model.TaskStatusTodo)})
	if err != nil {
		t.Fatal(err)
	}
	if err = b.ownerLeaser().Enqueue(ctx, sqlite.QueueTaskRecord{AdmissionKey: poolidentity.Key(), Run: poolidentity.Admission(), TaskID: task.ID, RawPayload: json.RawMessage(`{"required_engine":"engine"}`)}); err != nil {
		t.Fatal(err)
	}
	row, err := b.ownerLeaser().LeaseTask(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.ownerTaskSvc().Claim(ctx, task.ID, b.ownerID()); err != nil {
		t.Fatal(err)
	}
	lease := executor.TaskLease{TaskID: task.ID, LeaseToken: row.LeaseToken, LeaseGeneration: row.LeaseGeneration, Run: row.Run}
	if err = b.bindExecution(ctx, &lease, row.RowID, row.LeaseGeneration); err != nil {
		t.Fatal(err)
	}
	binding := executor.LeaseBinding{ExecutionID: lease.ExecutionID, TaskID: task.ID, Lease: executor.LeaseRef{Token: row.LeaseToken, Generation: row.LeaseGeneration}}
	entered, release := make(chan struct{}), make(chan struct{})
	ack, err := json.Marshal(daemonproto.LeaseTokenParams{WorkerExecutionBinding: coreproto.BindingFromContext(executor.WithLeaseBinding(ctx, binding)), LeaseToken: row.LeaseToken})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.handleAck(ctx, ack); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		losses []executor.LeaseLoss
		err    error
	}
	result := make(chan outcome, 1)
	go func() {
		losses, checkErr := b.heartbeatLossesWithCheck(ctx, func(ctx context.Context, ref executor.LeaseRef) (executor.LeaseLossReason, error) {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return "", ctx.Err()
			}
			return b.ownerLeaser().CheckLeaseRef(ctx, ref)
		})
		result <- outcome{losses, checkErr}
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("heartbeat did not snapshot")
	}
	params, err := json.Marshal(coreproto.WorkerCompleteParams{WorkerExecutionBinding: coreproto.BindingFromContext(executor.WithLeaseBinding(ctx, binding)), LeaseToken: row.LeaseToken})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = b.handleComplete(ctx, params); err != nil {
		t.Fatal(err)
	}
	assertEscalateCrashQueueStatus(t, store, task.ID, "completed")
	if reason, checkErr := b.ownerLeaser().CheckLease(ctx, row.RowID); checkErr != nil || reason != executor.LeaseLossNotFound {
		t.Fatalf("terminal positive control: %s %v", reason, checkErr)
	}
	close(release)
	select {
	case got := <-result:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if len(got.losses) != 0 {
			t.Fatalf("healthy completion invented heartbeat loss: %+v", got.losses)
		}
	case <-ctx.Done():
		t.Fatal("heartbeat did not resume")
	}
}

func TestHeartbeatRechecksCaptureAfterStorageRead(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{"settled", "evicted", "specific_loss", "active_loss", "active_storage_error", "settled_storage_error"} {
		t.Run(scenario, func(t *testing.T) {
			binding := executor.LeaseBinding{ExecutionID: "execution", TaskID: "task", Lease: executor.LeaseRef{Token: "lease"}}
			b := &daemonWorkerBackend{executions: map[string]workerExecution{binding.ExecutionID: {binding: binding, rowID: "row"}}}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			entered, release := make(chan struct{}), make(chan struct{})
			type outcome struct {
				losses []executor.LeaseLoss
				err    error
			}
			result := make(chan outcome, 1)
			storageErr := errors.New("storage unavailable")
			go func() {
				losses, err := b.heartbeatLossesWithCheck(ctx, func(context.Context, executor.LeaseRef) (executor.LeaseLossReason, error) {
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return "", ctx.Err()
					}
					if scenario == "active_storage_error" || scenario == "settled_storage_error" {
						return "", storageErr
					}
					return executor.LeaseLossNotFound, nil
				})
				result <- outcome{losses, err}
			}()
			select {
			case <-entered:
			case <-ctx.Done():
				t.Fatal("heartbeat did not snapshot")
			}
			b.mu.Lock()
			current := b.executions[binding.ExecutionID]
			switch scenario {
			case "settled", "settled_storage_error":
				b.markExecutionSettledLocked(binding)
			case "evicted":
				delete(b.executions, binding.ExecutionID)
			case "specific_loss":
				current.lost = executor.LeaseLossOwnerMismatch
				b.executions[binding.ExecutionID] = current
			}
			b.mu.Unlock()
			close(release)
			select {
			case got := <-result:
				switch scenario {
				case "active_storage_error":
					if !errors.Is(got.err, storageErr) {
						t.Fatalf("active storage error did not fail closed: %v", got.err)
					}
				case "active_loss", "specific_loss":
					want := executor.LeaseLossNotFound
					if scenario == "specific_loss" {
						want = executor.LeaseLossOwnerMismatch
					}
					if got.err != nil || len(got.losses) != 1 || got.losses[0].Reason != want || got.losses[0].ExecutionID != binding.ExecutionID {
						t.Fatalf("heartbeat lost current loss authority: %+v %v", got.losses, got.err)
					}
				default:
					if got.err != nil || len(got.losses) != 0 {
						t.Fatalf("settled heartbeat retained stale authority: %+v %v", got.losses, got.err)
					}
				}
			case <-ctx.Done():
				t.Fatal("heartbeat did not resume")
			}
		})
	}
}
