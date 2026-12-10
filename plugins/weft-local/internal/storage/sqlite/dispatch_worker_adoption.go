package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayloadspec"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func (s *SQLiteStore) ValidateDispatchSessionExecution(ctx context.Context, id, _, _ string, _ map[string]string) error {
	var managed int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_session_reservations WHERE session_id=?`, id).Scan(&managed); err != nil {
		return err
	}
	if managed != 0 {
		return lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	return nil
}
func (t *txStore) ValidateDispatchSessionExecution(ctx context.Context, id, task, root string, m map[string]string) error {
	if _, err := t.tx.ExecContext(ctx, `UPDATE task_queue SET id=id WHERE 0`); err != nil {
		return err
	}
	var state, run, storedTask, storedRoot string
	err := t.tx.QueryRowContext(ctx, `SELECT state,COALESCE(run_id,''),task_id,repo_root FROM dispatch_session_reservations WHERE session_id=?`, id).Scan(&state, &run, &storedTask, &storedRoot)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	queueRoot := storage.CanonicalQueueRoot(root)
	sessionRoot := storage.CanonicalQueueRoot(storedRoot)
	if state != "transferred" || run != m["run_id"] || storedTask != task || !storage.LeaseRootAdmits(queueRoot, sessionRoot) || m["lease_root"] != root || m["lease_execution_id"] == "" || m["lease_worker_id"] == "" {
		return lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	generation, err := strconv.ParseInt(m["lease_generation"], 10, 64)
	if err != nil || generation <= 0 || strconv.FormatInt(generation, 10) != m["lease_generation"] {
		return lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	ref := executor.LeaseRef{Token: m["lease_queue_row_id"], Generation: m["lease_generation"]}
	if m["lease_id"] != worker.LeaseID(ref) {
		return lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	predicate, args := leaseAuthorityPredicate(ref, generation, m["lease_worker_id"], queueRoot, time.Now())
	predicate += ` AND task_id=? AND run_id=? AND CAST(run_attempt AS TEXT)=? AND weft_queue_root_matches(project_root, ?)`
	args = append(args, task, run, m["run_attempt"], sessionRoot)
	var payload []byte
	if err = t.tx.QueryRowContext(ctx, `SELECT task_spec FROM task_queue WHERE `+predicate, args...).Scan(&payload); errors.Is(err, sql.ErrNoRows) {
		return lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	} else if err != nil {
		return err
	}
	session, err := dispatchQueuedSessionID(payload)
	if err != nil || session != id {
		return lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	return nil
}

// Queue payloads have their existing typed envelope; the task input remains an
// open object, but authority-bearing projections reject ambiguous originals.
func dispatchQueuedSessionID(raw json.RawMessage) (string, error) {
	options := []jsonstrict.Option{jsonstrict.WithMaxDepth(jsonstrict.CompatibleMaxDepth), jsonstrict.WithMaxBytes(jsonstrict.OpenMaxBytes)}
	var envelope queuepayloadspec.Spec
	if err := jsonstrict.Project(raw, &envelope, options...); err != nil {
		return "", err
	}
	if len(envelope.TaskSpec) > 0 {
		raw = envelope.TaskSpec
	}
	object, err := jsonstrict.Object(raw, []string{"context"}, options...)
	if err != nil {
		return "", err
	}
	context, err := jsonstrict.Object(object["context"], []string{"extra"}, options...)
	if err != nil {
		return "", err
	}
	extra, err := jsonstrict.Object(context["extra"], []string{"work_session_id"}, options...)
	if err != nil {
		return "", err
	}
	var id string
	err = jsonstrict.Decode(extra["work_session_id"], &id, options...)
	return id, err
}
