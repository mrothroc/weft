package sqlite

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	hd "wefthq.dev/weft/sdlc-contract/humandecision"
)

var _ storage.HumanDecisionTx = (*txStore)(nil)

const humanDecisionSelect = `SELECT request_id,project_id,subject_kind,question,options_json,requested_by,created_at,state,revision,
 COALESCE(option_key,''),COALESCE(note,''),COALESCE(decided_by,''),COALESCE(actor,''),COALESCE(decided_at,''),COALESCE(knowledge_decision_id,''),COALESCE(effect,'')
 FROM human_decision_requests`

func scanHumanDecision(row scanner) (r model.HumanDecisionRequest, err error) {
	var opts string
	var a model.DecisionAnswerReceipt
	err = row.Scan(&r.ID, &r.ProjectID, &r.SubjectKind, &r.Question, &opts, &r.RequestedBy, &r.CreatedAt, &r.State, &r.Revision, &a.Option, &a.Note, &a.DecidedBy, &a.Actor, &a.DecidedAt, &a.KnowledgeDecisionID, &a.Effect)
	if err != nil {
		return r, err
	}
	if err = json.Unmarshal([]byte(opts), &r.Options); err != nil {
		return r, err
	}
	r.Version = hd.Version
	r.UpdatedAt = r.CreatedAt
	switch r.State {
	case "answered":
		a.RequestID = r.ID
		r.Answer = &a
		r.UpdatedAt = a.DecidedAt
	case "cancelled":
		r.Cancellation = &model.DecisionCancellation{Actor: a.Actor, Note: a.Note, CancelledAt: a.DecidedAt}
		r.UpdatedAt = a.DecidedAt
	}
	return r, nil
}

func (t *txStore) CreateHumanDecision(ctx context.Context, r *model.HumanDecisionRequest) error {
	opts, err := json.Marshal(r.Options)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO human_decision_requests
 (request_id,project_id,subject_kind,question,options_json,requested_by,created_at) VALUES(?,?,?,?,?,?,?)`, r.ID, r.ProjectID, r.SubjectKind, r.Question, string(opts), r.RequestedBy, r.CreatedAt)
	return err
}

func (t *txStore) GetHumanDecision(ctx context.Context, id string) (*model.HumanDecisionRequest, error) {
	return getByID(ctx, t.tx, humanDecisionSelect+" WHERE request_id=? AND subject_kind='project'", id, "human decision", scanHumanDecision)
}

func (t *txStore) ListHumanDecisions(ctx context.Context, f storage.HumanDecisionFilter) ([]model.HumanDecisionRequest, error) {
	conditions := []string{"subject_kind='project'"}
	var args []any
	appendProjectScope(&conditions, &args, "project_id", f.ProjectIDs)
	if f.State != "all" {
		conditions = append(conditions, "state=?")
		args = append(args, f.State)
	}
	return finishListOrdered(ctx, t.tx, humanDecisionSelect, conditions, args, " ORDER BY created_at ASC, request_id ASC", f.Limit, f.Offset, labels("human decision"), scanHumanDecision)
}

func (t *txStore) SettleHumanDecision(ctx context.Context, r *model.HumanDecisionRequest) error {
	var option, role, kb, effect any
	var actor, note string
	switch {
	case r.State == "answered" && r.Answer != nil && r.Cancellation == nil:
		a := r.Answer
		option, role, kb, effect = a.Option, a.DecidedBy, a.KnowledgeDecisionID, a.Effect
		actor, note = a.Actor, a.Note
	case r.State == "cancelled" && r.Cancellation != nil && r.Answer == nil:
		actor, note = r.Cancellation.Actor, r.Cancellation.Note
	default:
		return model.ErrInvalid
	}
	res, err := t.tx.ExecContext(ctx, `UPDATE human_decision_requests SET state=?,option_key=?,note=?,decided_by=?,actor=?,decided_at=?,knowledge_decision_id=?,effect=?,revision=revision+1
 WHERE request_id=? AND revision=? AND state='pending' AND subject_kind='project'`, r.State, option, note, role, actor, r.UpdatedAt, kb, effect, r.ID, r.Revision)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return model.ErrConflict
	}
	r.Revision++
	return nil
}
