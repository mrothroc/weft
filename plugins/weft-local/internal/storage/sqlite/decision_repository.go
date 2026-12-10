package sqlite

import (
	"context"
	"encoding/json"
	sqlite3 "modernc.org/sqlite/lib"
	"reflect"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.DecisionRepository = (*txStore)(nil)

func decisionConflict() error {
	return daemonproto.ErrorWithKind("CONFLICT", "native decision evidence conflict", daemonproto.ErrorKindLifecycleConflict)
}

// decisionConstraintError preserves storage failures while mapping duplicate
// evidence, including SQLite's distinct primary-key code, to the owner conflict.
func decisionConstraintError(err error) error {
	err = decisionClaimError(err)
	if isUniqueConstraintError(err) || isSQLiteError(err, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY) {
		return decisionConflict()
	}
	return err
}

func encodeDecision(r storage.DecisionRecord) ([]byte, error) {
	if !daemonproto.ValidLifecycleID(r.ProviderNamespace) || !daemonproto.ValidLifecycleID(r.RepoRoot) {
		return nil, decisionConflict()
	}
	raw, err := json.Marshal(r.Decision)
	if err != nil {
		return nil, err
	}
	if _, err = daemonproto.DecodeOutsideDecisionView(raw); err != nil {
		return nil, err
	}
	if r.Source != nil {
		raw, err = json.Marshal(r.Source)
		if err != nil {
			return nil, err
		}
		source, err := daemonproto.DecodeOutsideDecisionSource(raw)
		if err != nil {
			return nil, err
		}
		if source.Namespace() != r.ProviderNamespace || source.Entity() != r.Decision.EntityRef || r.Decision.Origin != "run" {
			return nil, decisionConflict()
		}
		if source.Admission != nil && source.Admission.RepoRoot != r.RepoRoot {
			return nil, decisionConflict()
		}
	} else if r.Decision.Origin == "run" {
		return nil, decisionConflict()
	}
	return json.Marshal(r)
}

func (t *txStore) CreateTaskDecision(ctx context.Context, r storage.DecisionRecord) error {
	raw, err := encodeDecision(r)
	if err != nil {
		return err
	}
	namespace, err := queueDedupNamespace(ctx, t.tx)
	if err != nil {
		return err
	}
	if namespace != r.ProviderNamespace || t.projectRoot != r.RepoRoot {
		return decisionConflict()
	}
	d := r.Decision
	// A deleted identity cannot be recreated as a different decision. The ledger
	// has no task/decision FK and retains used revisions for the owner lifetime.
	result, err := t.tx.ExecContext(ctx, `INSERT INTO task_decision_revisions(decision_id,revision) SELECT ?,? WHERE NOT EXISTS(SELECT 1 FROM task_decision_revisions WHERE decision_id=?)`, d.ID, d.Revision, d.ID)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return decisionConflict()
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO task_decisions(id,provider_namespace,repo_root,task_id,revision,outcome_id,created_at,resolved_at,worktree_path,consumption_state,tie_order,record)
 SELECT ?,?,?,?,?,?,?,?,?,?,COALESCE(MAX(tie_order),0)+1,? FROM task_decisions`, d.ID, r.ProviderNamespace, r.RepoRoot, d.EntityRef, d.Revision, d.OutcomeID, timefmt.Format(d.CreatedAt), decisionResolvedAt(r), d.WorktreePath, d.ConsumptionState, raw)
	return decisionConstraintError(err)
}
func decisionResolvedAt(r storage.DecisionRecord) any {
	if r.Decision.ResolvedAt == nil {
		return nil
	}
	return timefmt.Format(*r.Decision.ResolvedAt)
}
func (t *txStore) ReadTaskDecision(ctx context.Context, id string) (storage.DecisionRecord, error) {
	var raw []byte
	var r storage.DecisionRecord
	if err := t.tx.QueryRowContext(ctx, `SELECT record FROM task_decisions WHERE id=?`, id).Scan(&raw); err != nil {
		return r, err
	}
	if err := jsonstrict.Decode(raw, &r); err != nil {
		return r, err
	}
	_, err := encodeDecision(r)
	return r, err
}
func (t *txStore) ReplaceTaskDecision(ctx context.Context, expected string, r storage.DecisionRecord) error {
	old, err := t.ReadTaskDecision(ctx, r.Decision.ID)
	if err != nil {
		return err
	}
	if old.Decision.Revision != expected || r.Decision.Revision == expected {
		return decisionConflict()
	}
	// Origin, chronology and original run association cannot be rewritten by a
	// resolution or claim transition. Immutable receipts retain their own copies.
	if old.ProviderNamespace != r.ProviderNamespace || old.RepoRoot != r.RepoRoot || !reflect.DeepEqual(old.Source, r.Source) || !old.Decision.CreatedAt.Equal(r.Decision.CreatedAt) || old.Decision.OutcomeID != r.Decision.OutcomeID || old.Decision.EntityRef != r.Decision.EntityRef || old.Decision.Origin != r.Decision.Origin {
		return decisionConflict()
	}
	raw, err := encodeDecision(r)
	if err != nil {
		return err
	}
	if _, err = t.tx.ExecContext(ctx, `INSERT INTO task_decision_revisions(decision_id,revision) VALUES(?,?)`, r.Decision.ID, r.Decision.Revision); err != nil {
		if isUniqueConstraintError(err) || isSQLiteError(err, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY) {
			return decisionConflict()
		}
		return err
	}
	result, err := t.tx.ExecContext(ctx, `UPDATE task_decisions SET revision=?,resolved_at=?,worktree_path=?,consumption_state=?,record=? WHERE id=? AND revision=?`, r.Decision.Revision, decisionResolvedAt(r), r.Decision.WorktreePath, r.Decision.ConsumptionState, raw, r.Decision.ID, expected)
	if err != nil {
		return decisionClaimError(err)
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return decisionConflict()
	}
	return err
}
