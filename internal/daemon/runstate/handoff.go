package runstate

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
)

// RangeHandoff seals execution facts independently of eligibility bookkeeping.
// A sealed record is not a successor source until exact release is acknowledged.
type RangeHandoff struct {
	Version                   int
	Entry, End                string
	RunID, ExecutionID        string
	Attempt                   uint64
	Context                   executor.RunStateContext
	Revision                  uint64
	Result                    executor.WorkspaceResultRef
	ResultDigest, StateDigest string
	Terminal                  adhoclease.Receipt
	Phase                     string
}

func rangeDigest(value any) (string, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// SealRange is called only by the authority's terminal transaction hook. The
// connection is shared with the terminal receipt: neither may commit alone.
func (w *Writer) SealRange(ctx context.Context, conn *sql.Conn, entry, end string, result executor.WorkspaceResultRef, receipt adhoclease.Receipt) error {
	if err := w.bound(ctx); err != nil {
		return err
	}
	c := w.context
	if entry == "" || end == "" || entry == end || receipt.Version != 1 || receipt.RunID != c.Run.RunID || receipt.Attempt != c.Run.Attempt || receipt.Generation != c.Run.Lease.Generation || receipt.Kind != "complete" || receipt.OperationID == "" || receipt.Digest == "" || result.RepositoryCommonDir == "" || result.Branch == "" || result.HeadCommit == "" || result.BaseCommit == "" {
		return ErrConflict
	}
	state, err := load(ctx, conn, c.Run.RunID)
	if err != nil {
		return err
	}
	if !sameSubject(state.Context, c) || state.Context.ExecutionID != c.ExecutionID {
		return executor.ErrContinuityBindingMismatch
	}
	if state.Revision == 0 || state.ReservedFor != "" {
		return ErrConflict
	}
	for _, visit := range state.StageVisits {
		if visit.Status != "complete" {
			return ErrConflict
		}
	}
	digest, err := rangeDigest(state)
	if err != nil {
		return err
	}
	resultDigest, err := rangeDigest(result)
	if err != nil {
		return err
	}
	h := RangeHandoff{Version: 1, Entry: entry, End: end, RunID: state.RunID, ExecutionID: c.ExecutionID, Attempt: c.Run.Attempt, Context: c, Revision: state.Revision, Result: result, ResultDigest: resultDigest, StateDigest: digest, Terminal: receipt, Phase: "sealed"}
	raw, err := json.Marshal(h)
	if err != nil {
		return err
	}
	updated, err := conn.ExecContext(ctx, `UPDATE run_states SET handoff_json=? WHERE run_id=? AND revision=? AND handoff_json IS NULL`, raw, state.RunID, state.Revision)
	if err != nil {
		return err
	}
	n, err := updated.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	return nil
}

func readRange(ctx context.Context, q rowReader, id string) (RangeHandoff, error) {
	var h RangeHandoff
	var raw []byte
	if err := retryTransient(ctx, func() error {
		return q.QueryRowContext(ctx, `SELECT handoff_json FROM run_states WHERE run_id=?`, id).Scan(&raw)
	}); err != nil {
		return h, err
	}
	if len(raw) == 0 {
		return h, executor.ErrContinuityHandoffUnavailable
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return h, err
	}
	if h.Version != 1 || h.RunID != id || h.Revision == 0 || h.StateDigest == "" || h.Terminal.Kind != "complete" || h.Terminal.Version != 1 || h.Terminal.RunID != h.RunID || h.Terminal.Attempt != h.Attempt || h.Terminal.OperationID == "" || h.Terminal.Digest == "" || (h.Phase != "sealed" && h.Phase != "ready") {
		return h, ErrConflict
	}
	return h, nil
}

// ReadyRange is settlement-only bookkeeping, called under SettleRange after
// fencing, exact receipt reconciliation and closed task-binding verification.
func (w *Writer) ReadyRange(ctx context.Context, conn *sql.Conn, receipt adhoclease.Receipt) error {
	h, err := readRange(ctx, conn, w.context.Run.RunID)
	if err != nil {
		return err
	}
	if !sameSubject(h.Context, w.context) || h.ExecutionID != w.context.ExecutionID || h.Terminal != receipt {
		return executor.ErrContinuityBindingMismatch
	}
	state, err := load(ctx, conn, h.RunID)
	if err != nil {
		return err
	}
	digest, err := rangeDigest(state)
	if err != nil {
		return err
	}
	if state.Revision != h.Revision || digest != h.StateDigest {
		return ErrConflict
	}
	if h.Phase == "ready" {
		return nil
	}
	h.Phase = "ready"
	raw, err := json.Marshal(h)
	if err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, `UPDATE run_states SET handoff_json=? WHERE run_id=?`, raw, h.RunID)
	return err
}

// RangeHandoff reads a retained seal without granting execution or import rights.
func (w *Writer) RangeHandoff(ctx context.Context, id string) (RangeHandoff, error) {
	if _, err := w.Load(ctx, id); err != nil {
		return RangeHandoff{}, err
	}
	db, err := w.store.open(ctx, false)
	if err != nil {
		return RangeHandoff{}, err
	}
	defer func() { _ = db.Close() }()
	h, err := readRange(ctx, db, id)
	if err == nil && !sameSubject(h.Context, w.context) {
		return RangeHandoff{}, executor.ErrContinuityBindingMismatch
	}
	return h, err
}

// SelectRangePredecessor performs cold discovery, never reservation. A nominated
// source is still checked against the complete subject and ready receipt chain.
func (s *Store) SelectRangePredecessor(ctx context.Context, scope executor.ScopeTask, workflow executor.RunStateWorkflow, entry, author, sourceID string) (*RangeHandoff, error) {
	db, err := s.open(ctx, false)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	present, err := schemaPresent(ctx, db)
	if err != nil {
		return nil, err
	}
	if !present {
		return nil, nil
	}
	var version string
	if err = retryTransient(ctx, func() error {
		return db.QueryRowContext(ctx, `SELECT value FROM _run_state_meta WHERE key='schema_version'`).Scan(&version)
	}); err != nil {
		return nil, err
	}
	if version == "1" {
		return nil, nil
	}
	if err = checkSchema(ctx, db); err != nil {
		return nil, err
	}
	query := `SELECT run_id FROM run_states WHERE scope_id=? AND subject_owner=? AND subject_store=? AND COALESCE(task_ref,'')=? AND handoff_json IS NOT NULL ORDER BY run_id`
	args := []any{scope.ScopeID, scope.Subject.Owner, scope.Subject.Store, scope.Subject.TaskRef}
	if sourceID != "" {
		query = `SELECT run_id FROM run_states WHERE run_id=?`
		args = []any{sourceID}
	}
	var ids []string
	err = retryTransient(ctx, func() error {
		ids = ids[:0]
		rows, err := db.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		return errors.Join(rows.Err(), rows.Close())
	})
	if err != nil {
		return nil, err
	}
	var selected *RangeHandoff
	for _, id := range ids {
		h, err := readRange(ctx, db, id)
		if errors.Is(err, executor.ErrContinuityHandoffUnavailable) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if h.Context.ScopeID != scope.ScopeID || h.Context.Subject != scope.Subject || h.Context.Workflow != workflow || h.Context.AuthorRef != author {
			return nil, executor.ErrContinuityBindingMismatch
		}
		if h.End != entry || h.Phase != "ready" {
			if sourceID != "" {
				return nil, executor.ErrContinuityHandoffUnavailable
			}
			continue
		}
		state, err := load(ctx, db, id)
		if err != nil {
			return nil, err
		}
		if state.ReservedFor != "" {
			if sourceID != "" {
				return nil, ErrConflict
			}
			continue
		}
		if err = verifyRangeRecord(ctx, db, h, state); err != nil {
			return nil, err
		}
		if selected != nil {
			return nil, &executor.SessionContinuityError{Reason: "CONTINUITY_AMBIGUOUS"}
		}
		copy := h
		selected = &copy
	}
	if sourceID != "" && selected == nil {
		return nil, executor.ErrContinuityHandoffUnavailable
	}
	return selected, nil
}
func verifyRangeRecord(ctx context.Context, q rowReader, h RangeHandoff, state executor.RunState) error {
	if h.Phase != "ready" || !sameSubject(h.Context, state.Context) || h.ExecutionID != state.Context.ExecutionID {
		return executor.ErrContinuityBindingMismatch
	}
	if state.ReservedFor == "" {
		if state.Revision != h.Revision {
			return ErrConflict
		}
	} else if state.Revision != h.Revision+1 {
		return ErrConflict
	}
	// Reservation is separate bookkeeping; the sealed execution facts stay fixed.
	state.Revision = h.Revision
	state.ReservedFor = ""
	state.ReservationDigest = ""
	digest, err := rangeDigest(state)
	if err != nil {
		return err
	}
	if digest != h.StateDigest {
		return executor.ErrContinuityBindingMismatch
	}
	resultDigest, err := rangeDigest(h.Result)
	if err != nil {
		return err
	}
	if resultDigest != h.ResultDigest {
		return executor.ErrContinuityBindingMismatch
	}
	var count int
	err = retryTransient(ctx, func() error {
		return q.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_grants g JOIN adhoc_task_bindings b ON b.lease_token=g.lease_token JOIN adhoc_operations t ON t.operation_id=g.terminal_operation_id JOIN adhoc_operations r ON r.lease_token=g.lease_token WHERE g.run_id=? AND g.attempt=? AND g.generation=? AND g.owner_id=? AND g.source_root=? AND g.task_ref=? AND g.state='revoked' AND b.plugin_owner=? AND b.plugin_store_id=? AND b.actor_id=? AND b.phase='closed' AND t.operation_id=? AND t.request_digest=? AND t.kind='complete' AND t.state='confirmed' AND r.kind='release' AND r.state='confirmed'`, h.RunID, h.Attempt, h.Terminal.Generation, h.ExecutionID, h.Context.ScopeID, h.Context.Subject.TaskRef, h.Context.Subject.Owner, h.Context.Subject.Store, h.Context.AuthorRef, h.Terminal.OperationID, h.Terminal.Digest).Scan(&count)
	})
	if err != nil {
		return err
	}
	if count != 1 {
		return executor.ErrContinuityHandoffUnavailable
	}
	return nil
}

type rangeVerifier struct {
	store    *Store
	selected RangeHandoff
}

// RangeVerifier rechecks the selected immutable seal and physical receipts on
// every import, including again inside its reservation transaction.
func (s *Store) RangeVerifier(h RangeHandoff) executor.HandoffVerifier { return &rangeVerifier{s, h} }
func (v *rangeVerifier) Verify(ctx context.Context, r executor.ImportRequest) (executor.VerifiedHandoff, error) {
	db, err := v.store.open(ctx, false)
	if err != nil {
		return executor.VerifiedHandoff{}, err
	}
	defer func() { _ = db.Close() }()
	return v.verifyTransaction(ctx, db, r)
}
func (v *rangeVerifier) verifyTransaction(ctx context.Context, q rowReader, r executor.ImportRequest) (executor.VerifiedHandoff, error) {
	h, err := readRange(ctx, q, r.SourceRunID)
	if err != nil {
		return executor.VerifiedHandoff{}, err
	}
	expected := v.selected
	if h.RunID != expected.RunID || h.Revision != expected.Revision || h.StateDigest != expected.StateDigest || h.ResultDigest != expected.ResultDigest || h.End != expected.End || h.Terminal != expected.Terminal || !sameSubject(h.Context, expected.Context) || r.SourceRevision != h.Revision || r.Scope.ScopeID != h.Context.ScopeID || r.Scope.Subject != h.Context.Subject || r.AuthorRef != h.Context.AuthorRef || r.Workflow != h.Context.Workflow || r.HandoffReceipt != h.Terminal.OperationID+":"+h.Terminal.Digest {
		return executor.VerifiedHandoff{}, executor.ErrContinuityBindingMismatch
	}
	artifact := h.ResultArtifact()
	if r.Result != artifact {
		return executor.VerifiedHandoff{}, executor.ErrContinuityBindingMismatch
	}
	state, err := load(ctx, q, h.RunID)
	if err != nil {
		return executor.VerifiedHandoff{}, err
	}
	if state.ReservedFor != "" && state.ReservedFor != r.TargetRunID {
		return executor.VerifiedHandoff{}, ErrConflict
	}
	if err = verifyRangeRecord(ctx, q, h, state); err != nil {
		return executor.VerifiedHandoff{}, err
	}
	return executor.VerifiedHandoff{SourceRunID: h.RunID, SourceRevision: h.Revision, RangeCompleted: true, Target: r.Scope, AuthorRef: h.Context.AuthorRef, Workflow: h.Context.Workflow, Result: artifact}, nil
}
func (h RangeHandoff) ResultArtifact() executor.RunStateArtifact {
	raw, _ := json.Marshal(h.Result)
	return executor.RunStateArtifact{Reference: h.Result.Branch, Digest: h.ResultDigest, Content: string(raw)}
}
