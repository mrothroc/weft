package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"testing"

	"github.com/google/uuid"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/event"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// These characterizations initially exercise the task-ID transport on the
// pre-fix tree. After migration the captured grant must travel over the guarded
// scheduler route; the same successor-state assertions remain binding.
func fencingCall(t *testing.T, call MethodHandler, p any) error {
	t.Helper()
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	_, err = call(t.Context(), raw)
	return err
}

func fencingReplacement(t *testing.T, f *redispatchFixture, a daemon.WorkLease) daemon.WorkLease {
	t.Helper()
	if err := f.backend.queue.Nack(t.Context(), a.LeaseToken, "replace A"); err != nil {
		t.Fatal(err)
	}
	b, err := f.lease(t)
	if err != nil {
		t.Fatal(err)
	}
	if b.Item.Key != a.Item.Key || b.LeaseToken == a.LeaseToken {
		t.Fatal("replacement did not install an independent acquisition")
	}
	return b
}

func TestSchedulerFencing_StaleTerminal(t *testing.T) {
	for _, kind := range []string{"complete", "fail", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			f, _ := recoveryFixture(t)
			id := f.createTask(t, "stale "+kind)
			a, err := f.lease(t)
			if err != nil {
				t.Fatal(err)
			}
			fencingSession(t, f, a)
			p := fencingCommand(t, a, fencingTerminal(kind, id))
			b := fencingReplacement(t, f, a)
			fencingSession(t, f, b)
			before := fencingSnapshot(t, f, id)
			err = fencingCall(t, f.backend.handleLifecycleApply, p)
			var pe *transport.ProtocolError
			if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
				t.Errorf("stale A terminal: want typed dispatch_lifecycle_fenced, got %v", err)
			}
			if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
				t.Error("stale A terminal changed B's task/claim/head/session/evidence")
			}
		})
	}
}
func fencingTerminal(kind, task string) daemonproto.SchedulerLifecycleCommand {
	switch kind {
	case "complete":
		return daemonproto.SchedulerLifecycleCommand{Kind: kind, Summary: fencingPtr("terminal summary")}
	case "fail":
		return daemonproto.SchedulerLifecycleCommand{Kind: kind, Reason: fencingPtr("terminal failure")}
	default:
		return daemonproto.SchedulerLifecycleCommand{Kind: "escalate", Event: &coreexec.EscalationEvent{TaskID: task, Question: "human input?", Options: []string{"investigate manually"}, Metadata: map[string]string{"cause": "fixture"}}}
	}
}

func fencingCommand(t *testing.T, w daemon.WorkLease, c daemonproto.SchedulerLifecycleCommand) daemonproto.SchedulerLifecycleApplyParams {
	t.Helper()
	a := hostproto.SchedulerAcquisitionFromLease(w)
	d, err := daemonproto.SchedulerLifecycleCommandDigest(a, c)
	if err != nil {
		t.Fatal(err)
	}
	return daemonproto.SchedulerLifecycleApplyParams{Version: 1, Acquisition: a, EffectID: uuid.NewString(), CommandDigest: d, Command: c}
}

type fencingProgressUpdater struct {
	event.TaskUpdater
	backend *daemonSchedulerBackend
	frozen  daemonproto.SchedulerLifecycleApplyParams
}

func (u fencingProgressUpdater) LogProgress(ctx context.Context, task string, n int, notes string) error {
	if task != u.frozen.Acquisition.TaskID || n != *u.frozen.Command.Percentage || notes != *u.frozen.Command.Notes {
		return errors.New("progress changed after capture")
	}
	raw, err := json.Marshal(u.frozen)
	if err != nil {
		return err
	}
	_, err = u.backend.handleLifecycleApply(ctx, raw)
	return err
}
func fencingProgress(t *testing.T, f *redispatchFixture, w daemon.WorkLease, n int, notes string) fencingProgressUpdater {
	return fencingProgressUpdater{backend: f.backend, frozen: fencingCommand(t, w, daemonproto.SchedulerLifecycleCommand{Kind: "progress", Percentage: &n, Notes: &notes})}
}

func TestSchedulerFencing_BufferedProgress(t *testing.T) {
	f, _ := recoveryFixture(t)
	id := f.createTask(t, "buffered A")
	a, err := f.lease(t)
	if err != nil {
		t.Fatal(err)
	}
	updater := fencingProgress(t, f, a, 63, "buffered A must not reach B")
	buffer := make(chan executor.Event, 1)
	buffer <- executor.ProgressEvent{TaskID: id, Percentage: 63, Message: "buffered A must not reach B"}
	close(buffer)
	_ = fencingReplacement(t, f, a)
	before, err := f.store.ListTaskProgress(t.Context(), storage.TaskProgressFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	p := event.NewProcessor(updater, settlementBridgeSessions{}, nil)
	p.Process(t.Context(), buffer)
	after, err := f.store.ListTaskProgress(t.Context(), storage.TaskProgressFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("buffered A progress was applied after loss under B")
	}
}

func TestSchedulerFencing_ValidHolder(t *testing.T) {
	f, _ := recoveryFixture(t)
	id := f.createTask(t, "current holder")
	a, err := f.lease(t)
	if err != nil {
		t.Fatal(err)
	}
	updater := fencingProgress(t, f, a, 42, "valid buffered progress")
	buffer := make(chan executor.Event, 1)
	buffer <- executor.ProgressEvent{TaskID: id, Percentage: 42, Message: "valid buffered progress"}
	close(buffer)
	event.NewProcessor(updater, settlementBridgeSessions{}, nil).Process(t.Context(), buffer)
	rows, err := f.store.ListTaskProgress(t.Context(), storage.TaskProgressFilter{TaskID: id})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Notes != "valid buffered progress" {
		t.Fatalf("valid-holder progress did not commit: %+v", rows)
	}
	enterSchedulerCheckedWork(t, f, a)
	summary := "valid terminal"
	if err := fencingCall(t, f.backend.handleLifecycleApply, fencingCommand(t, a, daemonproto.SchedulerLifecycleCommand{Kind: "complete", Summary: &summary})); err != nil {
		t.Fatal(err)
	}
	f.assertLifecycle(t, id, model.TaskStatusCompleted, "")
}

type fencingHydrator func(context.Context, map[string]any) (*executor.Quest, error)

func (h fencingHydrator) Hydrate(ctx context.Context, p map[string]any) (*executor.Quest, error) {
	return h(ctx, p)
}

func TestSchedulerFencing_RollbackBarrier(t *testing.T) {
	for _, site := range []string{"hydrate", "marshal"} {
		t.Run(site, func(t *testing.T) {
			f, observed := fencingObservedFixture(t)
			id := f.createTask(t, "rollback predecessor")
			original := f.backend.hydrator
			var successor *model.Task
			var successorSnapshot []byte
			var predecessor daemonproto.SchedulerAcquisition
			f.backend.hydrator = fencingHydrator(func(ctx context.Context, args map[string]any) (*executor.Quest, error) {
				// The handler is paused after A's real grant. Independent service /
				// queue operations install B before the failure resumes.
				acq := fencingHeadAcquisition(t, f, id)
				predecessor = acq
				if _, err := f.backend.queue.UpdateAcquisition(ctx, acq, daemonproto.MethodSchedulerNack, 0); err != nil {
					return nil, err
				}
				b, err := f.lease(t)
				if err != nil {
					return nil, err
				}
				if b.Item.Key != id {
					t.Fatal("B did not acquire the same task")
				}
				fencingSession(t, f, b)
				successorSnapshot = fencingSnapshot(t, f, id)
				successor, err = f.store.GetTask(ctx, id)
				if err != nil {
					return nil, err
				}
				if site == "hydrate" {
					return nil, errors.New("injected hydration failure")
				}
				quest, err := original.Hydrate(ctx, args)
				if err != nil {
					return nil, err
				}
				if quest.Context.Extra == nil {
					quest.Context.Extra = map[string]any{}
				}
				quest.Context.Extra["marshal_failure"] = func() {}
				return quest, nil
			})
			r := NewRegistry()
			r.Register(hostproto.ComponentDaemon, daemonproto.MethodSchedulerLease, f.backend.handleLease)
			raw, err := json.Marshal(daemonproto.SchedulerLeaseParams{Version: 1, Window: daemonproto.FrontierWindow{IDs: []string{f.releaseID}}})
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.HandleRequest(t.Context(), "barrier", hostproto.ComponentDaemon, daemonproto.MethodSchedulerLease, raw)
			if err == nil {
				t.Fatal("failure injection did not fail the registered lease handler")
			}
			if successor == nil {
				t.Fatalf("barrier did not install B: %v", err)
			}
			after, err := f.store.GetTask(t.Context(), id)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(successor, after) {
				t.Fatal("A hydration/marshal rollback released B's current claim")
			}
			if !reflect.DeepEqual(successorSnapshot, fencingSnapshot(t, f, id)) {
				t.Fatal("A rollback changed B's task, head, session or evidence")
			}
			observed.mu.Lock()
			updates := append([]fencingUpdateObservation(nil), observed.updates...)
			observed.mu.Unlock()
			if len(updates) != 2 || updates[1].operation != daemonproto.MethodSchedulerNack || updates[1].acquisition != predecessor {
				t.Fatalf("rollback did not use captured-A conditional Nack (no task-ID release/Ack fallback): calls=%d", len(updates))
			}
		})
	}
}

func TestSchedulerFencing_TerminalPositiveControls(t *testing.T) {
	for _, kind := range []string{"complete", "fail", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			f, _ := recoveryFixture(t)
			id := f.createTask(t, "valid "+kind)
			manual, err := f.store.BeginWorkSession(t.Context(), model.BeginWorkSession{TaskID: id, RepoRoot: f.store.WorkflowProjectRoot(), AgentID: "manual", ExecutionSource: "manual"})
			if err != nil {
				t.Fatal(err)
			}
			a, err := f.lease(t)
			if err != nil {
				t.Fatal(err)
			}
			sid := fencingSession(t, f, a)
			updater := fencingProgress(t, f, a, 42, "current holder progress")
			if err = updater.LogProgress(t.Context(), id, 42, "current holder progress"); err != nil {
				t.Fatal(err)
			}
			if kind == "complete" {
				enterSchedulerCheckedWork(t, f, a)
			}
			history, err := f.store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: id})
			if err != nil {
				t.Fatal(err)
			}
			p := fencingCommand(t, a, fencingTerminal(kind, id))
			if err = fencingCall(t, f.backend.handleLifecycleApply, p); err != nil {
				t.Fatal("current holder terminal was not acknowledged", err)
			}
			expected := model.TaskStatusCompleted
			if kind == "fail" {
				expected = model.TaskStatusBlocked
			}
			if kind == "escalate" {
				expected = model.TaskStatusEscalated
			}
			f.assertLifecycle(t, id, expected, "")
			afterHistory, err := f.store.ListStatusTransitions(t.Context(), storage.StatusLogFilter{TaskID: id})
			if err != nil || len(afterHistory) != len(history)+1 {
				t.Fatal("terminal receipt omitted required status audit", err)
			}
			sess, err := f.store.GetWorkSession(t.Context(), sid)
			if err != nil || sess.Status != model.WorkSessionStatusEnded {
				t.Fatal("terminal did not close owned session", sess, err)
			}
			foreign, err := f.store.GetWorkSession(t.Context(), manual.ID)
			if err != nil || foreign.Status != model.WorkSessionStatusActive {
				t.Fatal("terminal closed an unrelated manual session", err)
			}
			var receipts int
			if err = f.store.DB().QueryRow(`SELECT count(*) FROM dispatch_lifecycle_receipts WHERE authority_kind='task_execution' AND acquisition_id=? AND effect_slot='terminal'`, a.AcquisitionID).Scan(&receipts); err != nil || receipts != 1 {
				t.Fatal("terminal missing its single receipt", receipts, err)
			}
			before := fencingSnapshot(t, f, id)
			if err = fencingCall(t, f.backend.handleLifecycleApply, p); err != nil {
				t.Fatal("same-acquisition terminal replay refused", err)
			}
			if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
				t.Fatal("terminal replay repeated effects")
			}
			if err = fencingCall(t, f.backend.handleAck, daemonproto.SchedulerLeaseTokenParams{Version: 1, Acquisition: hostproto.SchedulerAcquisitionFromLease(a)}); err != nil {
				t.Fatal("receipt bookkeeping failed", err)
			}
		})
	}
}

func TestSchedulerCompletionRequiresCheckedWork(t *testing.T) {
	f, _ := recoveryFixture(t)
	id := f.createTask(t, "release-checked scheduler completion")
	lease, err := f.lease(t)
	if err != nil {
		t.Fatal(err)
	}
	before := fencingSnapshot(t, f, id)
	complete := fencingCommand(t, lease, fencingTerminal("complete", id))
	err = fencingCall(t, f.backend.handleLifecycleApply, complete)
	var refusal *transport.ProtocolError
	want := "task " + id + " must move to in_progress (or the workflow's work state) after claiming before completing"
	if !errors.As(err, &refusal) || refusal.Code != "INVALID_PARAMS" || refusal.ErrorKind() != "release_check_required" || refusal.Message != want {
		t.Fatalf("unchecked scheduler completion: %v", err)
	}
	if !reflect.DeepEqual(before, fencingSnapshot(t, f, id)) {
		t.Fatal("refused completion changed task, history, session, or acquisition")
	}
	enterSchedulerCheckedWork(t, f, lease)
	if err := fencingCall(t, f.backend.handleLifecycleApply, complete); err != nil {
		t.Fatalf("checked scheduler completion: %v", err)
	}
	f.assertLifecycle(t, id, model.TaskStatusCompleted, "")
}

func enterSchedulerCheckedWork(t *testing.T, f *redispatchFixture, lease daemon.WorkLease) {
	t.Helper()
	from, state := string(model.TaskStatusClaimed), string(model.TaskStatusInProgress)
	command := daemonproto.SchedulerLifecycleCommand{Kind: "workflow_state", From: &from, State: &state}
	if err := fencingCall(t, f.backend.handleLifecycleApply, fencingCommand(t, lease, command)); err != nil {
		t.Fatalf("scheduler checked work entry: %v", err)
	}
}
