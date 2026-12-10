package sqlite

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/executor"
)

// RecheckLeaseMutation uses the held writer, with time sampled after the caller's
// second-store writer wait. It cannot fall back to a root-store preflight.
func (l *SQLiteTaskLeaser) RecheckLeaseMutation(ctx context.Context) error {
	scope, inside := ctx.Value(leaseTransactionKey{}).(leaseTransaction)
	b, ok := executor.LeaseBindingFromContext(ctx)
	if !inside || !ok {
		return errors.New("active lease transaction required")
	}
	generation, err := parseLeaseGeneration(b.Lease)
	if err != nil {
		return err
	}
	predicate, args := boundLeaseAuthorityPredicate(ctx, b.Lease, generation, l.workerID, l.queueRoot, l.now().UTC())
	var task string
	err = scope.tx.QueryRowContext(ctx, `SELECT task_id FROM task_queue WHERE `+predicate, args...).Scan(&task)
	// The task compare is unreachable here: WithLeaseMutation's admission already
	// bound token to task in this held transaction, and a row's task never changes
	// (TestPoolRunStateIdentityFence/task). It stays as part of the shared predicate.
	if err == nil && task == b.TaskID {
		return nil
	}
	reason, checkErr := l.checkLeaseRefSQL(ctx, b.Lease, scope.tx)
	if checkErr != nil {
		reason = executor.LeaseLossRenewalUnavailable
	} else if reason == "" {
		reason = executor.LeaseLossRenewalRefused
	}
	return l.leaseRefusal(ctx, b.Lease, reason, err)
}

// ReadMutationPayload reads only the queue row whose grant the ambient provider
// transaction already admitted. The payload remains the enqueue-time snapshot.
func (l *SQLiteTaskLeaser) ReadMutationPayload(ctx context.Context) (json.RawMessage, string, error) {
	scope, inside := ctx.Value(leaseTransactionKey{}).(leaseTransaction)
	b, ok := executor.LeaseBindingFromContext(ctx)
	if !inside || !ok {
		return nil, "", errors.New("lease transaction required for execution payload")
	}
	var raw json.RawMessage
	var root string
	err := scope.tx.QueryRowContext(ctx, `SELECT task_spec,COALESCE(project_root,'') FROM task_queue WHERE id=? AND task_id=?`, b.Lease.Token, b.TaskID).Scan(&raw, &root)
	return raw, root, err
}
