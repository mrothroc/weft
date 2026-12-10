package sqlite

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayloadspec"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.DispatchAdmissionStore = (*SQLiteStore)(nil)

func (s *SQLiteStore) DispatchAcceptanceContract(ctx context.Context) (daemonproto.DispatchLifecycleContractResult, error) {
	namespace, err := queueDedupNamespace(ctx, s.db)
	if err != nil {
		return daemonproto.DispatchLifecycleContractResult{}, err
	}
	return daemonproto.DispatchLifecycleContractResult{
		Version: daemonproto.DispatchLifecycleContractResultVersion, Contract: daemonproto.DispatchLifecycleContract,
		ProviderNamespace: namespace, Acceptance: "atomic-enqueue-v1", SessionOwnership: "exclusive-reservation-v1",
		Retention: "authority-lifetime", Methods: daemonproto.DispatchLifecycleMethods(),
		GuardedDispatchModes: []string{daemonproto.DispatchModePoll},
	}, nil
}

// SubmitDispatch is the only production queue admission port. The complete
// request is decoded before the writer; current inventory is consulted only
// after a matching historical receipt has had a chance to settle the call.
func (s *SQLiteStore) SubmitDispatch(ctx context.Context, raw json.RawMessage, checks ...storage.DispatchAdmissionPolicy) (out hostproto.EnqueueResult, err error) {
	p, err := hostproto.DecodeGuardedEnqueueParams(raw)
	if err != nil {
		return out, err
	}
	var req dispatch.EnqueueRequest
	if err = jsonstrict.Decode(p.Request, &req, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err != nil {
		return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	task := QueueTaskRecord{TaskID: req.TaskID, AdmissionKey: req.AdmissionKey, Run: req.Run, ExpectedDedupNamespaceID: p.ExpectedDedupNamespaceID, ProjectRoot: req.Labels["project_root"]}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).acceptDispatch(ctx, p, task, checks...)
		return e
	})
	return out, err
}
func mappedDispatchAdmission(p hostproto.EnqueueParams) (QueueTaskRecord, error) {
	var req dispatch.EnqueueRequest
	if err := jsonstrict.Decode(p.Request, &req, jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes), jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth)); err != nil {
		return QueueTaskRecord{}, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	engine, err := dispatch.ResolveLocalEngine(req.RequiredEngine, p.AvailableExecutors)
	if err != nil {
		return QueueTaskRecord{}, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	req.RequiredEngine = engine
	spec, err := dispatch.LocalQueueSpecFromRequest(req)
	if err != nil {
		return QueueTaskRecord{}, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	payload, err := queuepayloadspec.Encode(queuepayloadspec.Spec{TaskSpec: spec.TaskSpec, RequiredEngine: spec.RequiredEngine, Contract: spec.Contract, Workflow: spec.Workflow})
	if err != nil {
		return QueueTaskRecord{}, err
	}
	return prepareDispatchAdmission(p, payload)
}
