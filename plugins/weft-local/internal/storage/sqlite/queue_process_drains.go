package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type processHoldGrant struct {
	id, task, worker, root, run, status string
	attempt                             uint64
	generation                          int64
	required                            bool
}

func readProcessHoldGrant(ctx context.Context, q querier, id string) (processHoldGrant, error) {
	var g processHoldGrant
	err := q.QueryRowContext(ctx, "SELECT id,task_id,coalesce(leased_by,''),project_root,coalesce(run_id,''),coalesce(run_attempt,0),lease_generation,status,process_drain_hold_required FROM task_queue WHERE id=?", id).Scan(&g.id, &g.task, &g.worker, &g.root, &g.run, &g.attempt, &g.generation, &g.status, &g.required)
	return g, err
}
func positiveProcessGeneration(raw string) (int64, error) {
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n <= 0 || strconv.FormatInt(n, 10) != raw {
		return 0, storage.ErrProcessHoldFence
	}
	return n, nil
}

func (s *SQLiteStore) GetProcessHold(ctx context.Context, id string) (*storage.ProcessHold, error) {
	return getProcessHold(ctx, s.db, id)
}
func (t *txStore) GetProcessHold(ctx context.Context, id string) (*storage.ProcessHold, error) {
	return getProcessHold(ctx, t.tx, id)
}
func (s *SQLiteStore) ListProcessHolds(ctx context.Context) ([]storage.ProcessHold, error) {
	return listProcessHolds(ctx, s.db)
}
func (t *txStore) ListProcessHolds(ctx context.Context) ([]storage.ProcessHold, error) {
	return listProcessHolds(ctx, t.tx)
}

func getProcessHold(ctx context.Context, q querier, id string) (*storage.ProcessHold, error) {
	var raw, checkpoint []byte
	var provider, worker, queue, task, run, root, materialRoot, state, materialState, checkpointState, token, execution, host string
	var revision, attempt uint64
	var generation, retirement int64
	var digest, receipt, proof sql.NullString
	err := q.QueryRowContext(ctx, `SELECT binding_json,provider,worker_id,queue_id,task_id,run_id,registered_root,material_root,run_attempt,lease_generation,hold_revision,retirement_generation,capacity_state,material_state,checkpoint_state,retained_checkpoint_json,retained_checkpoint_digest,release_receipt_json,lease_token,execution_id,host_namespace,retirement_proof_json FROM worker_process_holds WHERE hold_id=?`, id).Scan(&raw, &provider, &worker, &queue, &task, &run, &root, &materialRoot, &attempt, &generation, &revision, &retirement, &state, &materialState, &checkpointState, &checkpoint, &digest, &receipt, &token, &execution, &host, &proof)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, storage.ErrProcessHoldNotFound
	}
	if err != nil {
		return nil, err
	}
	var h storage.ProcessHold
	if err := json.Unmarshal(raw, &h); err != nil {
		return nil, errors.New("invalid retained process hold")
	}
	gen, err := positiveProcessGeneration(h.Lease.Generation)
	if err != nil || h.ID != id || h.Provider != provider || h.WorkerID != worker || h.QueueID != queue || h.TaskID != task || h.RunID != run || h.Root != root || h.MaterialRoot != materialRoot || h.Attempt != attempt || gen != generation || h.Lease.Token != token || h.ExecutionID != execution || h.HostNamespace != host {
		return nil, errors.New("retained process hold identity mismatch")
	}
	var recovery sql.NullString
	var pending sql.NullString
	if err = q.QueryRowContext(ctx, "SELECT recovery_record_json,pending_census_id FROM worker_process_holds WHERE hold_id=?", id).Scan(&recovery, &pending); err != nil {
		return nil, err
	}
	if recovery.Valid {
		record, e := public.DecodeProcessRecoveryRecord([]byte(recovery.String))
		if e != nil {
			return nil, e
		}
		h.Recovery = &record
	}
	h.PendingCensusID = pending.String
	h.Revision = revision
	h.RetirementGeneration = strconv.FormatInt(retirement, 10)
	h.CapacityState = state
	if state == "proven_drained" {
		if !proof.Valid {
			return nil, storage.ErrProcessHoldConflict
		}
		d, e := public.DecodeProcessDrain([]byte(proof.String))
		if e != nil || d.State != "proven_drained" {
			return nil, storage.ErrProcessHoldConflict
		}
	}
	h.MaterialState = materialState
	h.CheckpointState = checkpointState
	h.RetainedCheckpointJSON = checkpoint
	h.RetainedCheckpointDigest = digest.String
	if checkpointState == "retained" {
		sum := sha256.Sum256(checkpoint)
		if hex.EncodeToString(sum[:]) != digest.String {
			return nil, errors.New("retained checkpoint digest mismatch")
		}
	}
	if receipt.Valid {
		r, err := public.DecodeWorkerReleaseHoldResult([]byte(receipt.String))
		if err != nil {
			return nil, errors.New("invalid retained hold release receipt")
		}
		h.Release = &r
	}
	return &h, nil
}
func listProcessHolds(ctx context.Context, q querier) ([]storage.ProcessHold, error) {
	rows, err := q.QueryContext(ctx, "SELECT hold_id FROM worker_process_holds ORDER BY held_at,hold_id")
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	err = rows.Err()
	if closeErr := rows.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	holds := make([]storage.ProcessHold, 0, len(ids))
	for _, id := range ids {
		h, err := getProcessHold(ctx, q, id)
		if err != nil {
			return nil, err
		}
		holds = append(holds, *h)
	}
	return holds, nil
}

// PreserveProcessHold exists only on the transaction-scoped optional port.
func (t *txStore) PreserveProcessHold(ctx context.Context, h storage.ProcessHold) (storage.ProcessHold, error) {
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.TaskID != h.TaskID || binding.Run.RunID != h.RunID || binding.Run.Attempt != h.Attempt || binding.Lease != h.Lease || binding.ExecutionID != h.ExecutionID {
		return storage.ProcessHold{}, storage.ErrProcessHoldFence
	}
	if err := reserveLeaseWriter(ctx, t.tx); err != nil {
		return storage.ProcessHold{}, err
	}
	return insertProcessHold(ctx, t.tx, h)
}

func insertProcessHold(ctx context.Context, tx *sql.Tx, h storage.ProcessHold) (storage.ProcessHold, error) {
	// Preserve the original canonical anchor before aliases can be retargeted.
	// An unavailable anchor remains ambiguous and admission refuses conservatively.
	if canonical, err := canonicalProcessMaterialRoot(h.MaterialRoot); err == nil {
		h.MaterialRoot = canonical
	}
	gen, err := positiveProcessGeneration(h.Lease.Generation)
	if err != nil || h.ID == "" || h.Provider == "" || h.WorkerID == "" || h.QueueID == "" || h.TaskID == "" || h.RunID == "" || h.Attempt == 0 || h.Attempt > math.MaxInt64 || h.Lease.Token == "" || h.HeldAt.IsZero() {
		return storage.ProcessHold{}, storage.ErrProcessHoldFence
	}
	drain, err := json.Marshal(h.Drain)
	if err != nil {
		return storage.ProcessHold{}, storage.ErrProcessHoldConflict
	}
	decoded, err := public.DecodeProcessDrain(drain)
	if err != nil || decoded.State != "unknown" {
		return storage.ProcessHold{}, storage.ErrProcessHoldConflict
	}
	var existing string
	err = tx.QueryRowContext(ctx, "SELECT hold_id FROM worker_process_holds WHERE hold_id=? OR (provider=? AND queue_id=? AND run_id=? AND run_attempt=? AND lease_generation=?)", h.ID, h.Provider, h.QueueID, h.RunID, h.Attempt, gen).Scan(&existing)
	if err == nil {
		old, err := getProcessHold(ctx, tx, existing)
		if err != nil {
			return storage.ProcessHold{}, err
		}
		left, right := h, *old
		left.ID = right.ID
		left.HeldAt = right.HeldAt
		left.Revision = right.Revision
		left.CapacityState = right.CapacityState
		left.MaterialState = right.MaterialState
		left.RetirementGeneration = right.RetirementGeneration
		left.Release = right.Release
		left.CheckpointState = right.CheckpointState
		left.RetainedCheckpointJSON = right.RetainedCheckpointJSON
		left.RetainedCheckpointDigest = right.RetainedCheckpointDigest
		if left.ExecutionID == "" {
			left.ExecutionID = right.ExecutionID
		}
		if left.ObservedAt != nil && right.ObservedAt != nil && left.ObservedAt.Equal(*right.ObservedAt) {
			left.ObservedAt = right.ObservedAt
		}
		if !left.Equal(right) {
			return storage.ProcessHold{}, storage.ErrProcessHoldConflict
		}
		return *old, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return storage.ProcessHold{}, err
	}
	{
		q, err := readProcessHoldGrant(ctx, tx, h.QueueID)
		queueRoot := storage.CanonicalQueueRoot(h.Root)
		if err != nil || q.task != h.TaskID || q.run != h.RunID || q.attempt != h.Attempt || q.generation != gen || q.worker != h.WorkerID || q.status != "leased" || !q.required || !storage.LeaseRootAdmits(queueRoot, storage.QueueSessionRoot(queueRoot, q.root)) {
			return storage.ProcessHold{}, storage.ErrProcessHoldFence
		}
		h.RetirementGeneration = h.Lease.Generation
	}
	retirement, err := positiveProcessGeneration(h.RetirementGeneration)
	if err != nil || retirement < gen {
		return storage.ProcessHold{}, storage.ErrProcessHoldFence
	}
	h.Revision = 1
	h.CapacityState = "held"
	h.MaterialState = "unknown"
	h.Release = nil
	if err := captureProcessHoldCheckpoint(ctx, tx, &h); err != nil {
		return storage.ProcessHold{}, err
	}
	raw, err := json.Marshal(h)
	if err != nil {
		return storage.ProcessHold{}, errors.New("cannot encode private process hold")
	}
	var checkpoint, digest any
	if h.CheckpointState == "retained" {
		checkpoint = []byte(h.RetainedCheckpointJSON)
		digest = h.RetainedCheckpointDigest
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO worker_process_holds(hold_id,provider,worker_id,registered_root,host_namespace,queue_id,task_id,run_id,run_attempt,execution_id,lease_token,lease_generation,retirement_generation,session_id,workspace_id,workspace_root,material_root,held_at,observed_at,binding_json,process_drain_json,checkpoint_state,retained_checkpoint_json,retained_checkpoint_digest) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		h.ID, h.Provider, h.WorkerID, h.Root, h.HostNamespace, h.QueueID, h.TaskID, h.RunID, h.Attempt, h.ExecutionID, h.Lease.Token, gen, retirement, h.SessionID, h.WorkspaceID, h.WorkspaceRoot, h.MaterialRoot, formatTime(h.HeldAt), formatNullableTime(h.ObservedAt), raw, string(drain), h.CheckpointState, checkpoint, digest)
	if err != nil {
		return storage.ProcessHold{}, err
	}
	if err == nil {
		err = freezeProcessRecoveryInventory(ctx, tx, h.ID, h.QueueID, gen)
	}
	return h, err
}

// Preserve the complete original SQL record, including command/ledger fields,
// without decoding and then re-encoding a subset of the active checkpoint DTO.
func captureProcessHoldCheckpoint(ctx context.Context, tx *sql.Tx, h *storage.ProcessHold) error {
	rows, err := tx.QueryContext(ctx, "PRAGMA table_info(gate_checkpoints)")
	if err != nil {
		return err
	}
	var names []string
	for rows.Next() {
		var cid, required, pk int
		var name, kind string
		var d any
		if err := rows.Scan(&cid, &name, &kind, &required, &d, &pk); err != nil {
			_ = rows.Close()
			return err
		}
		names = append(names, name)
	}
	err = rows.Err()
	if closeErr := rows.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	quoted := make([]string, len(names))
	values := make([]any, len(names))
	dest := make([]any, len(names))
	for i, name := range names {
		quoted[i] = `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
		dest[i] = &values[i]
	}
	err = tx.QueryRowContext(ctx, "SELECT "+strings.Join(quoted, ",")+" FROM gate_checkpoints WHERE task_id=?", h.TaskID).Scan(dest...)
	h.RetainedCheckpointJSON = nil
	h.RetainedCheckpointDigest = ""
	if errors.Is(err, sql.ErrNoRows) {
		h.CheckpointState = "absent"
		return nil
	}
	if err != nil {
		return err
	}
	record := map[string]any{}
	for i, name := range names {
		record[name] = values[i]
	}
	if record["lease_token"] != h.Lease.Token || record["lease_generation"] != h.Lease.Generation || h.ExecutionID != "" && record["execution_id"] != h.ExecutionID {
		h.CheckpointState = "unavailable"
		return nil
	}
	if h.ExecutionID == "" {
		h.ExecutionID, _ = record["execution_id"].(string)
	}
	raw, err := json.Marshal(record)
	if err != nil {
		return errors.New("cannot retain original checkpoint")
	}
	sum := sha256.Sum256(raw)
	h.CheckpointState = "retained"
	h.RetainedCheckpointJSON = raw
	h.RetainedCheckpointDigest = hex.EncodeToString(sum[:])
	return nil
}

// A queue key is storage identity, not automatically the public lease token.
// Recover a token only from retained checkpoint authority or a matching public
// fingerprint of the known local producer's candidate; otherwise refuse.
func recoverMigrationProcessLease(tx *sql.Tx, h *storage.ProcessHold, fingerprint string) error {
	var token, execution string
	err := tx.QueryRow("SELECT lease_token,execution_id FROM gate_checkpoints WHERE task_id=? AND lease_generation=?", h.TaskID, h.Lease.Generation).Scan(&token, &execution)
	if err == nil && token != "" {
		if h.ExecutionID != "" && execution != h.ExecutionID {
			return errors.New("process-drain migration found conflicting checkpoint execution")
		}
		h.Lease.Token = token
		if h.ExecutionID == "" {
			h.ExecutionID = execution
		}
		if fingerprint != "" && coreworker.LeaseID(h.Lease) != fingerprint {
			return errors.New("process-drain migration found conflicting lease evidence")
		}
		return nil
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if fingerprint == "" || coreworker.LeaseID(h.Lease) != fingerprint {
		return errors.New("process-drain migration cannot recover original public lease")
	}
	return nil
}

// ConfigureProcessDrainPolicy is provider configuration captured before publication.
// It is deliberately unrelated to the worker's free-form labels.
func (l *SQLiteTaskLeaser) ConfigureProcessDrainPolicy(provider string, maxParallel int) error {
	if provider == "" || maxParallel <= 0 {
		return storage.ErrProcessHoldFence
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.activeRows) != 0 || l.processDrainProvider != "" {
		return storage.ErrProcessHoldFence
	}
	l.processDrainProvider = provider
	l.processDrainMaxParallel = maxParallel
	return nil
}

// preserveUnknownGrantDebt runs under the reserved writer, before any acquisition
// identity can be discarded. A queue row from the local producer supplies its
// authentic token; recorded checkpoint/session authority must agree with it.
func preserveUnknownGrantDebt(ctx context.Context, tx *sql.Tx, id string, now time.Time) (bool, error) {
	g, err := readProcessHoldGrant(ctx, tx, id)
	if err != nil {
		return false, err
	}
	if !g.required {
		return false, nil
	}
	var existing string
	err = tx.QueryRowContext(ctx, "SELECT hold_id FROM worker_process_holds WHERE queue_id=? AND run_id=? AND run_attempt=? AND lease_generation=?", id, g.run, g.attempt, g.generation).Scan(&existing)
	if err == nil {
		h, e := getProcessHold(ctx, tx, existing)
		if e != nil {
			return false, e
		}
		return h.CapacityState == "held", nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	h := storage.ProcessHold{ID: uuid.NewString(), Provider: "weft-local", WorkerID: g.worker, Root: g.root, HostNamespace: "local", QueueID: id, TaskID: g.task, RunID: g.run, Attempt: g.attempt, Lease: executor.LeaseRef{Token: id, Generation: strconv.FormatInt(g.generation, 10)}, MaterialRoot: g.root, HeldAt: now.UTC(), Drain: public.ProcessDrain{State: "unknown", Evidence: []execproc.ProcessEvidence{}, Reason: "unavailable"}}
	rows, err := tx.QueryContext(ctx, "SELECT id,metadata_json FROM work_sessions WHERE task_id=?", g.task)
	if err != nil {
		return false, err
	}
	var fingerprint string
	for rows.Next() {
		var sid, raw string
		if err = rows.Scan(&sid, &raw); err != nil {
			_ = rows.Close()
			return false, err
		}
		var m map[string]string
		if err = json.Unmarshal([]byte(raw), &m); err != nil {
			_ = rows.Close()
			return false, err
		}
		if m["lease_queue_row_id"] == id && m["lease_generation"] == h.Lease.Generation && m["run_id"] == g.run && m["lease_worker_id"] == g.worker {
			if h.SessionID != "" {
				_ = rows.Close()
				return false, storage.ErrProcessHoldFence
			}
			h.SessionID = sid
			h.ExecutionID = m["lease_execution_id"]
			fingerprint = m["lease_id"]
			if m["lease_root"] != "" {
				h.Root = m["lease_root"]
				h.MaterialRoot = h.Root
			}
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return false, err
	}
	// The known local producer uses queue id as token; verify any available
	// checkpoint or public fingerprint instead of borrowing another acquisition.
	if fingerprint != "" {
		if err = recoverMigrationProcessLease(tx, &h, fingerprint); err != nil {
			return false, err
		}
	} else {
		var token, execution string
		err = tx.QueryRowContext(ctx, "SELECT lease_token,execution_id FROM gate_checkpoints WHERE task_id=? AND lease_generation=?", h.TaskID, h.Lease.Generation).Scan(&token, &execution)
		if err == nil {
			if token != id {
				return false, storage.ErrProcessHoldFence
			}
			h.ExecutionID = execution
		} else if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	}
	_, err = insertProcessHold(ctx, tx, h)
	return err == nil, err
}

func processTaskHeld(ctx context.Context, q queueSQL, task string) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, "SELECT count(*) FROM worker_process_holds WHERE task_id=? AND material_state='unknown'", task).Scan(&n)
	return n != 0, err
}

// PreserveUnknownGrantDebt is an existing-writer recovery operation, not worker
// execution authority. Scheduler owners use it before touching the old grant.
func (t *txStore) PreserveUnknownGrantDebt(ctx context.Context, id string, at time.Time) (bool, error) {
	return preserveUnknownGrantDebt(ctx, t.tx, id, at)
}

func advanceOriginalProcessHoldFence(ctx context.Context, tx *sql.Tx, grant effectRetiredGrant) error {
	_, err := tx.ExecContext(ctx, `UPDATE worker_process_holds SET retirement_generation=?
		WHERE queue_id=? AND lease_generation=? AND retirement_generation=? AND run_id=? AND run_attempt=?`,
		grant.Generation+1, grant.QueueID, grant.Generation, grant.Generation, grant.RunID, grant.Attempt)
	return err
}

func (l *SQLiteTaskLeaser) ProcessDrainRequired(ctx context.Context, store storage.Store, ref executor.LeaseRef) (bool, error) {
	gen, err := parseLeaseGeneration(ref)
	if err != nil {
		return false, err
	}
	t, ok := store.(*txStore)
	if !ok {
		return false, errors.New("process custody requires native transaction")
	}
	g, err := readProcessHoldGrant(ctx, t.tx, ref.Token)
	if err != nil {
		return false, err
	}
	if !g.required {
		return false, nil
	} // Legacy loss-session bookkeeping stays unchanged.
	if g.generation != gen || g.worker != l.workerID {
		return false, storage.ErrProcessHoldFence
	}
	return true, nil
}

// RetainProcessHold shares the already-authenticated mutation's reserved writer.
func (l *SQLiteTaskLeaser) RetainProcessHold(ctx context.Context, store storage.Store, h storage.ProcessHold) (bool, error) {
	t, ok := store.(*txStore)
	if !ok {
		return false, errors.New("process custody requires guarded transaction")
	}
	g, err := readProcessHoldGrant(ctx, t.tx, h.QueueID)
	if err != nil {
		return false, err
	}
	if !g.required {
		return false, nil
	}
	h.Provider = "weft-local"
	h.HostNamespace = "local"
	if h.ID == "" {
		h.ID = uuid.NewString()
	}
	if h.MaterialRoot == "" {
		h.MaterialRoot = h.Root
	}
	binding, ok := executor.LeaseBindingFromContext(ctx)
	if !ok || binding.TaskID != h.TaskID || binding.ExecutionID != h.ExecutionID || binding.Lease != h.Lease || binding.Run.RunID != h.RunID || binding.Run.Attempt != h.Attempt {
		return false, storage.ErrProcessHoldFence
	}
	_, err = t.PreserveProcessHold(ctx, h)
	return err == nil, err
}

func (t *txStore) ReplayProcessHoldReport(ctx context.Context, binding executor.LeaseBinding, digest, worker, root string) (bool, error) {
	if err := reserveLeaseWriter(ctx, t.tx); err != nil {
		return false, err
	}
	holds, err := listProcessHolds(ctx, t.tx)
	if err != nil {
		return false, err
	}
	for _, h := range holds {
		if h.WorkerID != worker || h.Root != root || (binding.TaskID != "" && h.TaskID != binding.TaskID) || (binding.Run.RunID != "" && (h.RunID != binding.Run.RunID || h.Attempt != binding.Run.Attempt)) || h.ExecutionID != binding.ExecutionID || h.Lease != binding.Lease {
			continue
		}
		if h.ReportDigest == "" {
			return false, nil
		}
		if h.ReportDigest != digest {
			return false, storage.ErrProcessHoldConflict
		}
		g, err := readProcessHoldGrant(ctx, t.tx, h.QueueID)
		if err != nil {
			return false, err
		}
		generation, err := positiveProcessGeneration(h.RetirementGeneration)
		if err != nil {
			return false, err
		}
		if g.task != h.TaskID || g.run != h.RunID || g.attempt != h.Attempt || g.worker != worker || g.generation != generation || !g.required || g.status != "failed" {
			return false, storage.ErrProcessHoldFence
		}
		run, err := readQueueRun(ctx, t.tx, executor.LeaseRef{Token: h.QueueID, Generation: h.RetirementGeneration})
		if err != nil {
			return false, err
		}
		run.Lease = h.Lease
		if binding.Run.RunID != "" && !run.Equal(binding.Run) {
			return false, storage.ErrProcessHoldFence
		}
		return true, nil
	}
	return false, nil
}

// ConfigureProcessWorkspaceProfile is frozen with the provider's registration.
// An absent or future profile never asserts isolation. Legacy providers do not
// configure the process policy and retain their previous admission behavior.
func (l *SQLiteTaskLeaser) ConfigureProcessWorkspaceProfile(profile string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.activeRows) != 0 {
		return storage.ErrProcessHoldFence
	}
	switch profile {
	case public.ProcessDrainWorkspaceLeaseIsolated, public.ProcessDrainWorkspacePersistentRoot:
		l.processWorkspaceProfile = profile
	default:
		l.processWorkspaceProfile = ""
	}
	return nil
}

// CheckProcessWorkspaceAdmission repeats the grant predicate in the native Ack
// writer. A read-only check outside that writer is not admission authority.
func (l *SQLiteTaskLeaser) CheckProcessWorkspaceAdmission(ctx context.Context, store storage.Store) error {
	if l.processDrainProvider == "" {
		return nil
	}
	t, ok := store.(*txStore)
	if !ok {
		return &storage.ProcessWorkspaceRefusal{}
	}
	if err := reserveLeaseWriter(ctx, t.tx); err != nil {
		return &storage.ProcessWorkspaceRefusal{Err: err}
	}
	return l.checkProcessWorkspaceAdmission(ctx, t.tx)
}
func (l *SQLiteTaskLeaser) checkProcessWorkspaceAdmission(ctx context.Context, q querier) error {
	if l.processDrainProvider == "" || l.processWorkspaceProfile == public.ProcessDrainWorkspaceLeaseIsolated {
		return nil
	}
	rows, err := q.QueryContext(ctx, `SELECT material_root,host_namespace FROM worker_process_holds WHERE provider=? AND material_state='unknown'`, l.processDrainProvider)
	if err != nil {
		return &storage.ProcessWorkspaceRefusal{Err: err}
	}
	defer func() { _ = rows.Close() }()
	var target string
	for rows.Next() {
		var retained, host string
		if err := rows.Scan(&retained, &host); err != nil {
			return &storage.ProcessWorkspaceRefusal{Err: err}
		}
		if host != "local" {
			return &storage.ProcessWorkspaceRefusal{}
		}
		if target == "" {
			target, err = canonicalProcessMaterialRoot(l.projectRoot)
			if err != nil {
				return &storage.ProcessWorkspaceRefusal{Err: err}
			}
		}
		anchor, err := canonicalProcessMaterialRoot(retained)
		if err != nil {
			return &storage.ProcessWorkspaceRefusal{Err: err}
		}
		if processMaterialContains(anchor, target) || processMaterialContains(target, anchor) {
			return &storage.ProcessWorkspaceRefusal{}
		}
	}
	if err := rows.Err(); err != nil {
		return &storage.ProcessWorkspaceRefusal{Err: err}
	}
	return nil
}
func canonicalProcessMaterialRoot(path string) (string, error) {
	if path == "" || !filepath.IsAbs(path) {
		return "", errors.New("material location unavailable")
	}
	canonical, err := filepath.EvalSymlinks(filepath.Clean(path))
	if err != nil {
		return "", err
	}
	info, err := os.Stat(canonical)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", errors.New("material location is not a directory")
	}
	return canonical, nil
}
func processMaterialContains(parent, child string) bool {
	// Filesystem identity also covers case aliases on case-insensitive volumes.
	// Textual component containment remains a conservative path-anchor check.
	if parentInfo, err := os.Stat(parent); err == nil {
		for current := child; ; current = filepath.Dir(current) {
			if info, err := os.Stat(current); err == nil && os.SameFile(parentInfo, info) {
				return true
			}
			if next := filepath.Dir(current); next == current {
				break
			}
		}
	}
	relative, err := filepath.Rel(parent, child)
	return err == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) && !filepath.IsAbs(relative)
}

// ProcessDrainRunBinding copies the original stored acquisition inside the
// loss writer. This read grants no liveness, retirement or cleanup authority.
func (l *SQLiteTaskLeaser) ProcessDrainRunBinding(ctx context.Context, store storage.Store, ref executor.LeaseRef) (executor.RunBinding, error) {
	t, ok := store.(*txStore)
	if !ok {
		return executor.RunBinding{}, errors.New("process custody requires native transaction")
	}
	return readQueueRun(ctx, t.tx, ref)
}
