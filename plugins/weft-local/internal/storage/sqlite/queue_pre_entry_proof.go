package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type preEntryDecision struct {
	grant     effectRetiredGrant
	path, raw string
}

var errPreEntryProofWrite = errors.New("could not record verified pre-entry proof")

const preEntryDecisionKey = `run_id=? AND lease_token=? AND lease_generation=?`

func (d preEntryDecision) key() []any {
	return []any{d.grant.RunID, d.grant.QueueID, d.grant.Generation}
}

func (d preEntryDecision) insert(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO external_effect_pre_entry_decisions
		(run_id,lease_token,lease_generation,project_root,worktree_path,grant_json) VALUES(?,?,?,?,?,?)`,
		append(d.key(), d.grant.Source, d.path, d.raw)...)
	return err
}

// The decision deletion is provisional until the locked field write succeeds.
// A failed write rolls it back. A failed commit after a successful field write
// can be retried because writing the same field is idempotent.
func (d preEntryDecision) consume(ctx context.Context, tx *sql.Tx, slot *executor.ManagedEffectRecoverySlot) (bool, error) {
	result, err := tx.ExecContext(ctx, `DELETE FROM external_effect_pre_entry_decisions WHERE `+preEntryDecisionKey+
		` AND worktree_path=? AND grant_json=?`, append(d.key(), d.path, d.raw)...)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		return false, err
	}
	if slot != nil {
		if err := slot.RecordVerifiedPreEntry(); err != nil {
			return false, errors.Join(errPreEntryProofWrite, err)
		}
	}
	return true, nil
}

func (l *SQLiteTaskLeaser) sweepPreEntryDecisions(ctx context.Context, scope string, args []any) error {
	rows, err := l.db.QueryContext(ctx, `SELECT q.worktree_path,q.grant_json FROM external_effect_pre_entry_decisions q WHERE `+scope, args...)
	if err != nil {
		return err
	}
	var decisions []preEntryDecision
	for rows.Next() {
		var d preEntryDecision
		if err := rows.Scan(&d.path, &d.raw); err != nil {
			return errors.Join(err, rows.Close())
		}
		if err := json.Unmarshal([]byte(d.raw), &d.grant); err != nil {
			return errors.Join(err, rows.Close())
		}
		decisions = append(decisions, d)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, decision := range decisions {
		err := l.restorePreEntryDecision(ctx, decision)
		if errors.Is(err, errPreEntryProofWrite) {
			slog.WarnContext(ctx, "verified pre-entry discard proof could not be recorded")
		} else if err != nil {
			return err
		}
	}
	return nil
}

func (l *SQLiteTaskLeaser) restorePreEntryDecision(ctx context.Context, d preEntryDecision) error {
	if d.grant.missingEvidence() != "" || l.effectRecoveryOrigin(ctx, d.grant) != "" {
		return ctx.Err()
	}
	// Resolve the path on its recorded host. An inaccessible or redirected
	// locator supplies no evidence that the original worktree disappeared.
	path, err := executor.CanonicalWorktreePath(d.path)
	if err != nil || path != filepath.ToSlash(d.path) {
		return nil
	}
	_, err = os.Lstat(d.path)
	var slot *executor.ManagedEffectRecoverySlot
	if err == nil {
		slot, _ = d.grant.lockEffectRecoveryRecord(ctx, d.lease(), d.path)
		if slot == nil {
			return ctx.Err()
		}
		defer slot.Close()
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return l.withAcquisitionTx(ctx, nil, func(tx *sql.Tx, _ storage.Store) error {
		_, err := d.consume(ctx, tx, slot)
		return err
	})
}

func (d preEntryDecision) lease() executor.LeaseRef {
	return executor.LeaseRef{Token: d.grant.QueueID, Generation: strconv.FormatInt(d.grant.Generation, 10)}
}

func restorePrunePreEntryDecision(ctx context.Context, store storage.Store, record executor.WorktreeRecord, ref executor.LeaseRef, generation int64) (bool, error) {
	var d preEntryDecision
	err := withPreEntryDecisionTx(ctx, store, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT worktree_path,grant_json FROM external_effect_pre_entry_decisions
			WHERE `+preEntryDecisionKey+` AND worktree_path=?`, record.RunID, ref.Token, generation, record.RootDir).Scan(&d.path, &d.raw)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal([]byte(d.raw), &d.grant); err != nil {
		return false, err
	}
	if d.grant.RuntimeLocator == nil || d.grant.Source != record.SourceRoot || d.grant.RunID != record.RunID || d.lease() != ref {
		return false, nil
	}
	// Prune already discovered this exact local record. Resolve and lock it
	// again before consuming any proof, then recheck the persisted identity.
	slot, _ := d.grant.lockEffectRecoveryRecord(ctx, ref, d.path)
	if slot == nil {
		return false, ctx.Err()
	}
	defer slot.Close()
	var restored bool
	err = withPreEntryDecisionTx(ctx, store, func(tx *sql.Tx) error {
		var err error
		restored, err = d.consume(ctx, tx, slot)
		return err
	})
	return restored && err == nil, err
}

func withPreEntryDecisionTx(ctx context.Context, store storage.Store, fn func(*sql.Tx) error) error {
	return ownTxOn(ctx, store, func(scoped storage.Store) error {
		tx, ok := scoped.(*txStore)
		if !ok {
			return errors.New("pre-entry decision requires SQLite transaction")
		}
		return fn(tx.tx)
	})
}
