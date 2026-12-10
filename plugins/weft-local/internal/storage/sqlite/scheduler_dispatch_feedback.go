package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.SchedulerDispatchFeedbackStore = (*txStore)(nil)

func (t *txStore) RecordSchedulerDispatchOutcome(ctx context.Context, binding executor.LeaseBinding, kind string) error {
	scope, ok := ctx.Value(leaseTransactionKey{}).(leaseTransaction)
	if !ok || scope.tx != t.tx || binding.Run.Validate() != nil {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleRequired)
	}
	var raw []byte
	err := t.tx.QueryRowContext(ctx, `SELECT scheduler_origin FROM dispatch_lifecycle_handles WHERE authority_kind='submission' AND run_id=?`, binding.Run.RunID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) || err == nil && len(raw) == 0 {
		return nil
	}
	if err != nil {
		return err
	}
	transfer, err := daemonproto.DecodeSchedulerDispatchTransferReceipt(raw)
	if err != nil {
		return err
	}
	b := transfer.Binding
	h, err := readDispatchHead(ctx, t.tx, b)
	if err != nil {
		return err
	}
	var key, token, generation, status string
	var attempt uint64
	if err = t.tx.QueryRowContext(ctx, `SELECT admission_key,id,lease_generation,run_attempt,status FROM task_queue WHERE run_id=? AND task_id=?`, b.RunID, b.TaskID).Scan(&key, &token, &generation, &attempt, &status); err != nil {
		return err
	}
	if key != b.ProviderAdmissionKey || token != binding.Lease.Token || generation != binding.Lease.Generation || attempt != binding.Run.Attempt || (kind == "complete" && status != "completed") || (kind != "complete" && status != "failed") {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	prior, err := readSchedulerFeedback(ctx, t.tx, b)
	if err != nil {
		return err
	}
	receipt := daemonproto.SchedulerDispatchFeedbackReceipt{Version: 1, Binding: b, WorkerGrant: daemonproto.SchedulerDispatchWorkerGrant{Attempt: int(attempt), LeaseGeneration: generation, State: "historical"}, Outcome: kind, AcknowledgedAt: scope.now}
	if prior != nil {
		if prior.Binding != b || prior.WorkerGrant != receipt.WorkerGrant || prior.Outcome != kind {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		return nil
	}
	raw, err = json.Marshal(receipt)
	if err != nil {
		return err
	}
	digest, err := daemonproto.DispatchRequestDigest(raw)
	if err != nil {
		return err
	}
	return putAuthorityReceipt(ctx, t, submissionAuthority(b, h.handle, h.namespace), b.RunID, "scheduler_feedback", "scheduler_feedback", uuid.NewString(), digest, "", formatTime(scope.now), raw)
}

func readSchedulerFeedback(ctx context.Context, q querier, b daemonproto.DispatchLifecycleBinding) (*daemonproto.SchedulerDispatchFeedbackReceipt, error) {
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT receipt FROM dispatch_lifecycle_receipts WHERE authority_kind='submission' AND run_id=? AND effect_kind='scheduler_feedback'`, b.RunID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	receipt, err := daemonproto.DecodeSchedulerDispatchFeedbackReceipt(raw)
	if err != nil {
		return nil, err
	}
	if receipt.Binding != b {
		return nil, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	return &receipt, nil
}

// Keep generation conversion checked at the protocol boundary, including
// platforms where int is narrower than the native SQLite epoch.
func schedulerWorkerGrant(attempt int64, generation int64, state string) (*daemonproto.SchedulerDispatchWorkerGrant, error) {
	if attempt <= 0 || generation <= 0 || int64(int(attempt)) != attempt {
		return nil, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	return &daemonproto.SchedulerDispatchWorkerGrant{Attempt: int(attempt), LeaseGeneration: strconv.FormatInt(generation, 10), State: state}, nil
}
