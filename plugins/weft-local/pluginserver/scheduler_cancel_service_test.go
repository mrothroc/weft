package pluginserver

import (
	"encoding/json"
	"errors"
	"testing"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestSchedulerProducer_ExactProviderCancel(t *testing.T) {
	f := newRedispatchFixture(t)
	task := f.createTask(t, "cancel exact occurrence")
	selected := schedulerProducerLeaseCall(t, f, schedulerProducerLeaseRequest(t, f, "cancel-selection", "acquire"))
	p := daemonproto.SchedulerDispatchCancelParams{Version: 1, Origin: daemonproto.SchedulerDispatchOrigin{ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, WorkKey: task, OccurrenceID: selected.OccurrenceID, AdmissionKey: selected.AdmissionKey}, Source: &selected.Grant.Acquisition, EffectID: "cancel-source"}
	var err error
	p.CommandDigest, err = daemonproto.SchedulerDispatchCancelDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	r := schedulerProjectionRegistry(t, f)
	raw, _ := json.Marshal(p)
	response, err := r.HandleRequest(t.Context(), "cancel", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw)
	if err != nil {
		t.Fatalf("exact cancellation refused: %v", err)
	}
	first, err := daemonproto.DecodeSchedulerDispatchCancelResult(response)
	if err != nil || first.Result != "applied" {
		t.Fatalf("cancel receipt: %+v %v", first, err)
	}
	f.assertLifecycle(t, task, "cancelled", "")
	response, err = r.HandleRequest(t.Context(), "duplicate", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw)
	if err != nil {
		t.Fatal(err)
	}
	second, err := daemonproto.DecodeSchedulerDispatchCancelResult(response)
	if err != nil || first != second {
		t.Fatalf("cancel replay changed receipt: %+v %v", second, err)
	}
	// Replacing a durable source capture fences even an old successful receipt.
	if _, err = f.store.DB().Exec("UPDATE dispatch_lifecycle_handles SET generation=generation+1 WHERE authority_kind='task_execution' AND task_id=?", task); err != nil {
		t.Fatal(err)
	}
	_, err = r.HandleRequest(t.Context(), "stale", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw)
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
		t.Fatalf("old cancel receipt authorized successor: %v", err)
	}
}

func TestSchedulerProducer_CancelAcceptedFeedback(t *testing.T) {
	f, r, _, lease, selected := schedulerAcceptedWorker(t)
	p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1}
	raw, _ := json.Marshal(p)
	raw, err := r.HandleRequest(t.Context(), "before-cancel", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
	if err != nil {
		t.Fatal(err)
	}
	before, err := daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
	if err != nil || len(before.Observations) != 1 {
		t.Fatalf("current identity: %+v %v", before, err)
	}
	snapshot := before.Observations[0].Lifecycle
	command := daemonproto.SchedulerDispatchCancelParams{Version: 1, Origin: before.Observations[0].Transfer.Origin, Target: &daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: snapshot.Binding, Handle: snapshot.Handle, ExpectedProviderNamespace: selected.ProviderNamespace}, EffectID: "cancel-accepted"}
	command.CommandDigest, err = daemonproto.SchedulerDispatchCancelDigest(command)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(command)
	response, err := r.HandleRequest(t.Context(), "cancel-accepted", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := daemonproto.DecodeSchedulerDispatchCancelResult(response)
	if err != nil || receipt.Result != "applied" {
		t.Fatalf("cancel receipt %+v %v", receipt, err)
	}
	f.assertLifecycle(t, lease.TaskID, "cancelled", "")
	raw, _ = json.Marshal(p)
	raw, err = r.HandleRequest(t.Context(), "after-cancel", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
	if err != nil {
		t.Fatal(err)
	}
	after, err := daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Observations) != 1 || after.Observations[0].Outcome != "cancel" || after.Observations[0].Identity.State != "cancelled" || after.Observations[0].RecoveryHold != "" {
		t.Fatalf("accepted cancellation not durably observable: %+v", after)
	}
}

func TestSchedulerProducer_CancelReceiptDoesNotFollowSuccessor(t *testing.T) {
	f, r, _, lease, selected := schedulerAcceptedWorker(t)
	p := daemonproto.SchedulerDispatchReconcileParams{Version: 1, ProviderNamespace: selected.ProviderNamespace, RepoRoot: selected.RepoRoot, RunID: lease.Run.RunID, Limit: 1}
	raw, _ := json.Marshal(p)
	raw, err := r.HandleRequest(t.Context(), "snapshot", "daemon", daemonproto.MethodSchedulerDispatchReconcile, raw)
	if err != nil {
		t.Fatal(err)
	}
	result, err := daemonproto.DecodeSchedulerDispatchReconcileResult(raw)
	if err != nil {
		t.Fatal(err)
	}
	snapshot := result.Observations[0]
	cancel := daemonproto.SchedulerDispatchCancelParams{Version: 1, Origin: snapshot.Transfer.Origin, Target: &daemonproto.DispatchLifecycleReadParams{Version: 1, Binding: snapshot.Lifecycle.Binding, Handle: snapshot.Lifecycle.Handle, ExpectedProviderNamespace: selected.ProviderNamespace}, EffectID: "cancel-before-successor"}
	cancel.CommandDigest, err = daemonproto.SchedulerDispatchCancelDigest(cancel)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = json.Marshal(cancel)
	if _, err = r.HandleRequest(t.Context(), "cancel", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw); err != nil {
		t.Fatal(err)
	}
	// A different current capture is a successor even after it has settled and
	// no longer contributes a live hold. Receipt replay must still refuse it.
	if _, err = f.store.DB().Exec("UPDATE dispatch_lifecycle_handles SET generation=generation+1 WHERE authority_kind='task_execution' AND task_id=?", lease.TaskID); err != nil {
		t.Fatal(err)
	}
	_, err = r.HandleRequest(t.Context(), "old-receipt", "daemon", daemonproto.MethodSchedulerDispatchCancel, raw)
	var pe *transport.ProtocolError
	if !errors.As(err, &pe) || pe.ErrorKind() != daemonproto.ErrorKindLifecycleFenced {
		t.Fatalf("old candidate cancel replay followed replaced capture: %v", err)
	}
}
