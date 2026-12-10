package pluginserver

import (
	"context"
	"encoding/json"

	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/runtimeexecutor"
)

func (b *daemonSchedulerBackend) handleLeaseWithReservation(ctx context.Context, p daemonproto.SchedulerLeaseParams) (json.RawMessage, error) {
	result, err := b.queue.LeaseWithReservation(ctx, p)
	if err != nil {
		return nil, err
	}
	if result.State != "granted" || result.GrantState != "payload_pending" || p.Action == "resolve" {
		return schedulerResult(daemonproto.MethodSchedulerLease, p, result)
	}
	// Hydration follows the committed grant. Failure leaves its exact durable
	// payload_pending capture for bounded recovery, never a false negative seal.
	policy, ok := b.store.(storage.SchedulerDispatchPolicyStore)
	if !ok {
		return nil, lifecycleBridgeUnavailable()
	}
	selection := daemonproto.SchedulerDispatchSelection{Origin: daemonproto.SchedulerDispatchOrigin{ProviderNamespace: result.ProviderNamespace, RepoRoot: result.RepoRoot, WorkKey: result.Grant.Item.Key, OccurrenceID: result.OccurrenceID, AdmissionKey: result.AdmissionKey}, Source: result.Grant.Acquisition}
	var captured *model.Task
	err = policy.WithSchedulerPolicy(ctx, selection, time.Now, func(_ storage.Store, task *model.Task) error { copy := *task; captured = &copy; return nil })
	if err != nil {
		return nil, lifecycleBridgeError(err)
	}
	ctx = runtimeexecutor.WithPreclaimTask(ctx, captured)
	quest, err := b.hydrator.Hydrate(ctx, map[string]any{"task_id": result.Grant.Item.Key})
	if err != nil {
		return nil, workerProtocolError("INTERNAL", "scheduler hydration failed")
	}
	lease := *result.Grant
	payload := daemon.HydratedWorkPayload{Schema: daemon.HydratedWorkPayloadSchema, TaskID: lease.Item.Key, ScopeID: lease.Item.Metadata["release_id"], Priority: quest.Task.Priority, Quest: quest, Decision: daemon.LeaseDecision{Mode: "queue_selection", FrontierIDs: append([]string(nil), p.Window.IDs...), Selector: "scheduler.SelectWork", DependencyChecked: true}}
	lease.Item.Payload, err = json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	metadata := make(map[string]string, len(lease.Item.Metadata)+1)
	for k, v := range lease.Item.Metadata {
		metadata[k] = v
	}
	metadata["payload_schema"] = daemon.HydratedWorkPayloadSchema
	lease.Item.Metadata = metadata
	port, ok := b.store.(storage.SchedulerLifecycleStore)
	if !ok {
		return nil, lifecycleBridgeUnavailable()
	}
	result, err = port.PublishSchedulerLeasePayload(ctx, p, lease, b.queue.AdmissionTime)
	if err != nil {
		return nil, err
	}
	return schedulerResult(daemonproto.MethodSchedulerLease, p, result)
}
