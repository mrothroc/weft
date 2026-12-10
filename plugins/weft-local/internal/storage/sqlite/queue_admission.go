package sqlite

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/queuepayloadspec"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var ErrAdmissionConflict = errors.New("queue admission conflicts with immutable input")

// RunIdentityRequiredError preserves inspectable legacy rows without inventing
// identity. The queue row id is the weft-local lease token, a bearer that is
// never emitted, so the error carries the task id and the public lease
// fingerprint (worker.LeaseID) instead.
type RunIdentityRequiredError struct{ TaskID, LeaseID string }

// newRunIdentityRequired is the one constructor, so no site can put the raw
// row id into the error.
func newRunIdentityRequired(rowID, generation, taskID string) *RunIdentityRequiredError {
	return &RunIdentityRequiredError{TaskID: taskID, LeaseID: worker.LeaseID(executor.LeaseRef{Token: rowID, Generation: generation})}
}

func (e *RunIdentityRequiredError) Error() string {
	return fmt.Sprintf("run_identity_required: the queue row for task %s (lease %s) requires a new dispatch; review the retained row and dispatch anew", e.TaskID, e.LeaseID)
}
func (e *RunIdentityRequiredError) Reason() string { return "run_identity_required" }

// admissionShapePredicate is shared by acquisition and live-grant authority.
// It rejects unresolved identity; complete typed metadata is checked before grant.
func admissionShapePredicate(prefix string) string {
	return prefix + `admission_key IS NOT NULL AND trim(` + prefix + `admission_key)<>'' AND ` + prefix + `admission_digest IS NOT NULL AND ` + prefix + `run_id IS NOT NULL AND trim(` + prefix + `run_id)<>'' AND ` + prefix + `dispatched_at IS NOT NULL AND ` + prefix + `placement='pool' AND (` + prefix + `predecessor_run_id IS NULL OR ` + prefix + `predecessor_run_id<>` + prefix + `run_id) AND typeof(` + prefix + `run_attempt)='integer' AND ` + prefix + `run_attempt>=0`
}
func validatePoolAdmission(key string, run executor.RunAdmission) error {
	if strings.TrimSpace(key) == "" {
		return errors.New("pool admission key is required")
	}
	if err := run.Validate(); err != nil {
		return err
	}
	if run.DispatchedAt.IsZero() || run.Placement != "pool" {
		return errors.New("pool admission requires dispatch time and pool placement")
	}
	return nil
}
func admissionDigest(task QueueTaskRecord) (string, error) {
	decoder := json.NewDecoder(bytes.NewReader(task.RawPayload))
	decoder.UseNumber()
	var payload any
	if err := decoder.Decode(&payload); err != nil {
		return "", err
	}
	raw, err := json.Marshal(struct {
		TaskID      string
		Payload     any
		Priority    int
		ProjectRoot string
		Run         executor.RunAdmission
	}{task.TaskID, payload, task.Priority, task.ProjectRoot, task.Run})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}
func (l *SQLiteTaskLeaser) enqueueAdmission(ctx context.Context, task QueueTaskRecord) error {
	if task.TaskID == "" {
		return errors.New("enqueue task: task ID is required")
	}
	if err := validatePoolAdmission(task.AdmissionKey, task.Run); err != nil {
		return fmt.Errorf("enqueue task %s: %w", task.TaskID, err)
	}
	if err := queuepayloadspec.Validate(task.RawPayload); err != nil {
		return fmt.Errorf("enqueue task %s: %w", task.TaskID, err)
	}
	digest, err := admissionDigest(task)
	if err != nil {
		return err
	}
	tx, err := beginStoreTx(ctx, l.db, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // Resolved transactions need no second rollback.
	if err = l.enqueueAdmissionTx(ctx, tx.Tx, task, digest); err != nil {
		return err
	}
	return leaseCommitError(ctx, tx.Commit())
}

// Caller owns validation, the writer transaction and its final commit.
func (l *SQLiteTaskLeaser) enqueueAdmissionTx(ctx context.Context, tx *sql.Tx, task QueueTaskRecord, digest string) error {
	// Reserve the writer before lookup so independent providers cannot split a key.
	if _, err := tx.ExecContext(ctx, `UPDATE task_queue SET priority=priority WHERE 0`); err != nil {
		return err
	}
	if task.ExpectedDedupNamespaceID != "" {
		actual, err := queueDedupNamespace(ctx, tx)
		if err != nil {
			return err
		}
		if actual != task.ExpectedDedupNamespaceID {
			return ErrDedupNamespaceMismatch
		}
	}
	var stored string
	err := tx.QueryRowContext(ctx, `SELECT admission_digest FROM task_queue WHERE admission_key=?`, task.AdmissionKey).Scan(&stored)
	if err == nil {
		if stored != digest {
			return ErrAdmissionConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var duplicate int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM task_queue WHERE run_id=?`, task.Run.RunID).Scan(&duplicate); err != nil {
		return err
	}
	if duplicate != 0 {
		return ErrAdmissionConflict
	}
	if err := l.checkEnqueueDeadline(ctx); err != nil {
		return err
	}
	// The digest binds the original request spelling for idempotent replay.
	projectRoot := storage.CanonicalQueueRoot(task.ProjectRoot)
	_, err = tx.ExecContext(ctx, `INSERT INTO task_queue(id,task_id,task_spec,status,priority,project_root,admission_key,admission_digest,run_id,dispatched_at,placement,predecessor_run_id,run_attempt) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,0)`, uuid.NewString(), task.TaskID, task.RawPayload, queueStatusPending, task.Priority, projectRoot, task.AdmissionKey, digest, task.Run.RunID, timefmt.Format(task.Run.DispatchedAt), task.Run.Placement, nullPredecessor(task.Run.PredecessorRunID))
	if err != nil {
		return fmt.Errorf("enqueue task %s: %w", task.TaskID, err)
	}
	return l.checkEnqueueDeadline(ctx)
}

// checkEnqueueDeadline is called only while holding the serialized writer, for
// new admissions. Retained matching admissions are receipts, not new inserts.
func (l *SQLiteTaskLeaser) checkEnqueueDeadline(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if deadline, ok := ctx.Deadline(); ok && !l.now().UTC().Before(deadline) {
		return context.DeadlineExceeded
	}
	return nil
}

func nullPredecessor(id string) any {
	if id == "" {
		return nil
	}
	return id
}

// legacyIdentityRefusal only diagnoses rows admitted by the shared root rule.
// It cannot grant or mutate an acquisition.
func (l *SQLiteTaskLeaser) legacyIdentityRefusal(ctx context.Context, q queueSQL, ref executor.LeaseRef) error {
	root, args := leaseRootAdmission(l.queueRoot)
	where := "id=?"
	values := []any{ref.Token}
	if root != "" {
		where += " AND " + root
		values = append(values, args...)
	}
	var id, generation, taskID string
	err := q.QueryRowContext(ctx, `SELECT id,COALESCE(CAST(lease_generation AS TEXT),''),COALESCE(task_id,'') FROM task_queue WHERE `+where+` AND NOT (`+admissionShapePredicate("")+`)`, values...).Scan(&id, &generation, &taskID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return newRunIdentityRequired(id, generation, taskID)
}

func readQueueRun(ctx context.Context, q queueSQL, ref executor.LeaseRef) (executor.RunBinding, error) {
	run := executor.RunBinding{Lease: ref}
	var dispatched string
	var predecessor sql.NullString
	var attempt int64
	var version int
	var key sql.NullString
	err := q.QueryRowContext(ctx, `SELECT run_id,dispatched_at,placement,predecessor_run_id,COALESCE(grant_run_contract_version,1),admission_key,run_attempt FROM task_queue WHERE id=? AND lease_generation=?`, ref.Token, ref.Generation).Scan(&run.RunID, &dispatched, &run.Placement, &predecessor, &version, &key, &attempt)
	if err != nil {
		return run, err
	}
	run.DispatchedAt, err = timefmt.Parse(dispatched)
	if err != nil {
		return run, err
	}
	run.DispatchedAt = run.DispatchedAt.UTC()
	run.PredecessorRunID = predecessor.String
	if attempt <= 0 {
		return run, executor.ErrInvalidRunBinding
	}
	run.Attempt = uint64(attempt)
	if version == 2 {
		if !key.Valid || strings.TrimSpace(key.String) == "" {
			return run, &executor.MissingProviderAdmissionKeyError{}
		}
		run.ProviderAdmissionKey = key.String
	} else if version != 1 {
		return run, executor.ErrInvalidRunBinding
	}
	return run, run.Validate()
}
