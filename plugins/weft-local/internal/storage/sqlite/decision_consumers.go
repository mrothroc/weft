package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// DecisionContextStore implements the existing tool, shared resolver and
// observation ports only in explicit owner composition. No legacy table is read
// or written. Resolution remains record-only; the shared resolver separately
// owns its guarded reopen and best-effort publication, including partial results.
var _ escalation.EscalationProvider = (*DecisionContextStore)(nil)
var _ escalation.PendingCountProvider = (*DecisionContextStore)(nil)

func decisionEscalation(r storage.DecisionRecord) *escalation.Escalation {
	d := r.Decision
	return &escalation.Escalation{ID: d.ID, TaskID: d.EntityRef, Question: d.Question, Options: d.Options, Metadata: d.Metadata, CreatedAt: d.CreatedAt, ResolvedAt: d.ResolvedAt, Answer: d.Answer, ResolvedBy: d.ResolvedBy, ExecutorName: d.ExecutorName, ContextSummary: d.ContextSummary, WorktreePath: d.WorktreePath}
}

func (t *txStore) consumerDecision(ctx context.Context, id string) (storage.DecisionRecord, error) {
	r, err := t.ReadTaskDecision(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return r, escalation.ErrNotFound
	}
	if err != nil {
		return r, err
	}
	ns, err := queueDedupNamespace(ctx, t.tx)
	if err != nil {
		return r, err
	}
	if r.ProviderNamespace != ns || r.RepoRoot != t.projectRoot {
		return r, decisionConflict()
	}
	return r, nil
}

// consumerDecisionWritable never grants a settlement/publication permit. Even
// settled consumption remains irreversible after the task or queue disappears.
func (t *txStore) consumerDecisionWritable(ctx context.Context, d daemonproto.OutsideDecisionView) error {
	var held int
	err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM decision_consumption_claims WHERE (decision_id=? AND state IN ('reserved','bound','accepted','settled')) OR (task_id=? AND state IN ('reserved','bound','accepted'))`, d.ID, d.EntityRef).Scan(&held)
	if err != nil {
		return err
	}
	if held != 0 || d.ConsumptionState != "unclaimed" {
		return errors.Join(decisionConflict(), model.ErrConflict)
	}
	return nil
}

func (s *DecisionContextStore) GetEscalation(ctx context.Context, id string) (out *escalation.Escalation, err error) {
	err = s.ownTx(ctx, func(store storage.Store) error {
		r, e := store.(*txStore).consumerDecision(ctx, id)
		if e == nil {
			out = decisionEscalation(r)
		}
		return e
	})
	return out, err
}
func (s *DecisionContextStore) ResolveEscalation(ctx context.Context, id, answer, actor string) (out *escalation.Escalation, err error) {
	err = s.decisionConsumerWrite(ctx, func(t *txStore) error {
		r, e := t.consumerDecision(ctx, id)
		if e != nil {
			return e
		}
		if e = t.consumerDecisionWritable(ctx, r.Decision); e != nil {
			return e
		}
		expected := r.Decision.Revision
		r.Decision.Revision, e = model.GenerateID()
		if e != nil {
			return e
		}
		now := time.Now().UTC()
		r.Decision.ResolvedAt = &now
		r.Decision.Answer = answer
		r.Decision.ResolvedBy = actor
		if e = t.ReplaceTaskDecision(ctx, expected, r); e != nil {
			return e
		}
		out = decisionEscalation(r)
		return nil
	})
	return out, err
}

// InsertEscalation joins interchange's caller transaction. It preserves imported
// identity and chronology without fabricating run or delivery evidence.
func (t *txStore) InsertEscalation(ctx context.Context, e *escalation.Escalation) (*escalation.Escalation, error) {
	if e == nil || e.ID == "" || e.CreatedAt.IsZero() {
		return nil, daemonproto.LifecycleInvalid("decision_import")
	}
	ns, err := queueDedupNamespace(ctx, t.tx)
	if err != nil {
		return nil, err
	}
	revision, err := model.GenerateID()
	if err != nil {
		return nil, err
	}
	d := daemonproto.OutsideDecisionView{ID: e.ID, EntityRef: e.TaskID, Revision: revision, Origin: "interchange", Question: e.Question, Options: append([]string{}, e.Options...), Metadata: decisionConsumerMetadata(e.Metadata), CreatedAt: e.CreatedAt.UTC(), ResolvedAt: decisionConsumerResolvedAt(e.ResolvedAt), Answer: e.Answer, ResolvedBy: e.ResolvedBy, ExecutorName: e.ExecutorName, ContextSummary: e.ContextSummary, WorktreePath: e.WorktreePath, ConsumptionState: "unclaimed"}
	if err = t.consumerDecisionWritable(ctx, d); err != nil {
		return nil, err
	}
	r := storage.DecisionRecord{ProviderNamespace: ns, RepoRoot: t.projectRoot, Decision: d}
	if err = t.CreateTaskDecision(ctx, r); err != nil {
		return nil, err
	}
	return decisionEscalation(r), nil
}
func (s *DecisionContextStore) InsertEscalation(ctx context.Context, e *escalation.Escalation) (out *escalation.Escalation, err error) {
	err = s.decisionConsumerWrite(ctx, func(t *txStore) error {
		var e2 error
		out, e2 = t.InsertEscalation(ctx, e)
		return e2
	})
	return out, err
}

// UpdateEscalation edits imported content through the revision owner. Original
// run association, identity and chronology stay immutable, just as for resolution.
func (s *DecisionContextStore) UpdateEscalation(ctx context.Context, e *escalation.Escalation) (out *escalation.Escalation, err error) {
	if e == nil {
		return nil, daemonproto.LifecycleInvalid("decision_update")
	}
	err = s.decisionConsumerWrite(ctx, func(t *txStore) error {
		r, er := t.consumerDecision(ctx, e.ID)
		if er != nil {
			return er
		}
		if er = t.consumerDecisionWritable(ctx, r.Decision); er != nil {
			return er
		}
		if e.TaskID != r.Decision.EntityRef || !e.CreatedAt.Equal(r.Decision.CreatedAt) {
			return decisionConflict()
		}
		expected := r.Decision.Revision
		r.Decision.Revision, er = model.GenerateID()
		if er != nil {
			return er
		}
		d := &r.Decision
		d.Question = e.Question
		d.Options = append([]string{}, e.Options...)
		d.Metadata = decisionConsumerMetadata(e.Metadata)
		d.ResolvedAt = decisionConsumerResolvedAt(e.ResolvedAt)
		d.Answer = e.Answer
		d.ResolvedBy = e.ResolvedBy
		d.ExecutorName = e.ExecutorName
		d.ContextSummary = e.ContextSummary
		d.WorktreePath = e.WorktreePath
		if er = t.ReplaceTaskDecision(ctx, expected, r); er != nil {
			return er
		}
		out = decisionEscalation(r)
		return nil
	})
	return out, err
}
func (s *DecisionContextStore) DeleteEscalation(ctx context.Context, id string) error {
	return s.decisionConsumerWrite(ctx, func(t *txStore) error {
		r, err := t.consumerDecision(ctx, id)
		if errors.Is(err, escalation.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if err = t.consumerDecisionWritable(ctx, r.Decision); err != nil {
			return err
		}
		result, err := t.tx.ExecContext(ctx, `DELETE FROM task_decisions WHERE id=? AND revision=?`, id, r.Decision.Revision)
		if err != nil {
			return decisionConstraintError(err)
		}
		n, err := result.RowsAffected()
		if err == nil && n != 1 {
			return decisionConflict()
		}
		return err
	})
}
func (s *DecisionContextStore) listConsumerDecisions(ctx context.Context, pending bool, limit int) (out []*escalation.Escalation, err error) {
	out = []*escalation.Escalation{}
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		ns, e := queueDedupNamespace(ctx, t.tx)
		if e != nil {
			return e
		}
		query := `SELECT id FROM task_decisions WHERE provider_namespace=? AND repo_root=?`
		args := []any{ns, t.projectRoot}
		if pending {
			query += ` AND resolved_at IS NULL`
		}
		query += ` ORDER BY created_at ASC,tie_order ASC`
		if limit > 0 {
			query += ` LIMIT ?`
			args = append(args, limit)
		}
		rows, e := t.tx.QueryContext(ctx, query, args...)
		if e != nil {
			return e
		}
		var ids []string
		for rows.Next() {
			var id string
			if e = rows.Scan(&id); e != nil {
				_ = rows.Close()
				return e
			}
			ids = append(ids, id)
		}
		e = rows.Err()
		closeErr := rows.Close()
		if e != nil {
			return e
		}
		if closeErr != nil {
			return closeErr
		}
		for _, id := range ids {
			r, e := t.consumerDecision(ctx, id)
			if e != nil {
				return e
			}
			out = append(out, decisionEscalation(r))
		}
		return nil
	})
	return out, err
}
func (s *DecisionContextStore) ListPendingEscalations(ctx context.Context) ([]*escalation.Escalation, error) {
	return s.ListPendingEscalationsLimited(ctx, 0)
}
func (s *DecisionContextStore) ListPendingEscalationsLimited(ctx context.Context, limit int) ([]*escalation.Escalation, error) {
	return s.listConsumerDecisions(ctx, true, limit)
}
func (s *DecisionContextStore) ListAllEscalationsLimited(ctx context.Context, limit int) ([]*escalation.Escalation, error) {
	return s.listConsumerDecisions(ctx, false, limit)
}
func (s *DecisionContextStore) CountPendingEscalations(ctx context.Context) (int, error) {
	var count int
	err := s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		ns, e := queueDedupNamespace(ctx, t.tx)
		if e != nil {
			return e
		}
		return t.tx.QueryRowContext(ctx, `SELECT count(*) FROM task_decisions WHERE provider_namespace=? AND repo_root=? AND resolved_at IS NULL`, ns, t.projectRoot).Scan(&count)
	})
	return count, err
}

// Public decision records require concrete collections, including when the
// older import envelope omitted its optional options or metadata fields.
func decisionConsumerMetadata(metadata map[string]string) map[string]string {
	if metadata == nil {
		return map[string]string{}
	}
	return maps.Clone(metadata)
}

// Reserve the same SQLite writer as admission before observing mutable claims.
// The reservation grants no permit; all claim and revision checks still apply.
func (s *DecisionContextStore) decisionConsumerWrite(ctx context.Context, fn func(*txStore) error) error {
	return s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		if err := reserveLeaseWriter(ctx, t.tx); err != nil {
			return err
		}
		return fn(t)
	})
}

// Preserve timestamp instants from older envelopes while using the existing
// owner contract's UTC representation, as the legacy timestamp writer did.
func decisionConsumerResolvedAt(at *time.Time) *time.Time {
	if at == nil {
		return nil
	}
	utc := at.UTC()
	return &utc
}
