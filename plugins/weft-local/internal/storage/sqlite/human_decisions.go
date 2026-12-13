package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/escalation"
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

var _ storage.RunDecisionTx = (*txStore)(nil)

func (t *txStore) RunDatabase(ctx context.Context) (string, error) {
	var n int
	var name, path string
	err := t.tx.QueryRowContext(ctx, "PRAGMA database_list").Scan(&n, &name, &path)
	return path, err
}

// Capture the parked generation while the lifecycle writer still owns it.
// The delivered question and choices are materialized only on preparation.
func (t *txStore) bindHumanPause(ctx context.Context, task *model.Task, p *storage.PendingEscalation) error {
	_, err := t.tx.ExecContext(ctx, `INSERT INTO human_decision_requests
 (request_id,project_id,subject_kind,question,options_json,requested_by,created_at,owner_root,source_id,task_id,run_id,parked_at,source_fingerprint)
 VALUES(?,?,'run','','[]','runner',?,?,?,?,json_extract(?, '$.metadata.run_id'),?,?)`, storage.RunRequestID("pause", p.PauseID), task.ProjectID, timefmt.Format(p.CreatedAt), p.ProjectRoot, p.PauseID, p.TaskID, string(p.EventJSON), timefmt.Format(task.UpdatedAt), storage.DecisionFingerprint(p.EventJSON))
	return err
}

func (t *txStore) RunBinding(ctx context.Context, id string) (*storage.RunBinding, error) {
	var b storage.RunBinding
	var state string
	err := t.tx.QueryRowContext(ctx, `SELECT state,owner_root,source_id,task_id,project_id,coalesce(run_id,''),coalesce(parked_at,''),source_fingerprint,coalesce(escalation_id,''),coalesce(prepared_json,''),coalesce(resolved_at,'')
 FROM human_decision_requests WHERE request_id=? AND subject_kind='run'`, id).Scan(&state, &b.Root, &b.Source, &b.Task, &b.Project, &b.RunID, &b.Parked, &b.Fingerprint, &b.Escalation, &b.Prepared, &b.Resolved)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if b.Parked != "" {
		p, err := scanPendingEscalation(t.tx.QueryRowContext(ctx, `SELECT pause_id,task_id,project_root,payload_version,event_json,created_at FROM pending_escalations WHERE pause_id=? AND consumed_at IS NOT NULL`, b.Source))
		if err != nil {
			return nil, err
		}
		b.Intent = &p
	}
	if state == "answered" {
		r, err := scanHumanDecision(t.tx.QueryRowContext(ctx, humanDecisionSelect+" WHERE request_id=?", id))
		if err != nil {
			return nil, err
		}
		r.TaskID, r.RunID, r.EscalationID = b.Task, b.RunID, b.Escalation
		b.Receipt = &r
	}
	return &b, nil
}

func (t *txStore) GuardRun(ctx context.Context, task, id string) error {
	var held bool
	err := t.tx.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM dispatch_session_reservations WHERE task_id=?1 AND
 (state IN ('reserved','bound') OR (state='transferred' AND json_extract(CAST(request AS TEXT),'$.begin.metadata.escalation_id')=?2))) OR
 EXISTS(SELECT 1 FROM task_completion_locks WHERE task_id=?1) OR
 EXISTS(SELECT 1 FROM adhoc_task_guards WHERE task_id=?1) OR
 EXISTS(SELECT 1 FROM dispatch_lifecycle_handles WHERE task_id=?1 AND `+dispatchTaskHeldSQL("")+`) OR
 EXISTS(SELECT 1 FROM tasks WHERE id=?1 AND coalesce(locked_by,'')<>'') OR
 EXISTS(SELECT 1 FROM work_sessions WHERE task_id=?1 AND status='active' AND execution_source IN ('daemon.enqueue','daemon.redispatch','daemon.worker')) OR
 EXISTS(SELECT 1 FROM task_queue WHERE task_id=?1 AND status IN ('pending','leased'))`, task, id).Scan(&held)
	if err != nil {
		return err
	}
	if held {
		return model.ErrConflict
	}
	return nil
}

func runChanged(r sql.Result, err error) error {
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return model.ErrConflict
	}
	return nil
}

func (t *txStore) PrepareRun(ctx context.Context, r *model.HumanDecisionRequest, b storage.RunBinding) error {
	opts, err := json.Marshal(r.Options)
	if err != nil {
		return err
	}
	if b.Parked == "" {
		return runChanged(t.tx.ExecContext(ctx, `INSERT INTO human_decision_requests
 (request_id,project_id,subject_kind,question,options_json,requested_by,created_at,owner_root,source_id,task_id,source_fingerprint,escalation_id,prepared_json)
 VALUES(?,?,'run',?,?,?,?,?,?,?,?,?,?)`, r.ID, r.ProjectID, r.Question, string(opts), r.RequestedBy, r.CreatedAt, b.Root, b.Source, r.TaskID, b.Fingerprint, r.EscalationID, b.Prepared))
	}
	return runChanged(t.tx.ExecContext(ctx, `UPDATE human_decision_requests SET question=?,options_json=?,requested_by=?,created_at=?,run_id=?,escalation_id=?,prepared_json=?,revision=revision+1
 WHERE request_id=? AND state='pending' AND prepared_json IS NULL AND parked_at=? AND source_fingerprint=?`, r.Question, string(opts), r.RequestedBy, r.CreatedAt, r.RunID, r.EscalationID, b.Prepared, r.ID, b.Parked, b.Fingerprint))
}

func (t *txStore) ReleaseRun(ctx context.Context, id, prepared string) error {
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM human_decision_requests WHERE request_id=? AND prepared_json=? AND parked_at IS NULL AND state='pending'`, id, prepared); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(ctx, `UPDATE human_decision_requests SET prepared_json=NULL,revision=revision+1 WHERE request_id=? AND prepared_json=? AND state='pending'`, id, prepared)
	return err
}

func (t *txStore) SettleRun(ctx context.Context, r *model.HumanDecisionRequest, prepared string) error {
	a := r.Answer
	return runChanged(t.tx.ExecContext(ctx, `UPDATE human_decision_requests SET state='answered',option_key=?,note=?,decided_by=?,actor=?,decided_at=?,knowledge_decision_id=?,effect=?,prepared_json=NULL,revision=revision+1
 WHERE request_id=? AND state='pending' AND subject_kind='run' AND prepared_json=?`, a.Option, a.Note, a.DecidedBy, a.Actor, a.DecidedAt, a.KnowledgeDecisionID, a.Effect, r.ID, prepared))
}
func (t *txStore) BindResolution(ctx context.Context, id, at string) error {
	return runChanged(t.tx.ExecContext(ctx, `UPDATE human_decision_requests SET resolved_at=? WHERE request_id=? AND state='answered' AND resolved_at IS NULL`, at, id))
}

// Native settlement joins the receipt writer and retains the owner's claim
// and revision checks. A nil resolution is a read.
func (t *txStore) NativeRun(ctx context.Context, id string, answer *escalation.Escalation) (*escalation.Escalation, error) {
	if !t.decisionMode {
		return nil, model.ErrServiceUnavailable
	}
	r, err := t.consumerDecision(ctx, id)
	if err != nil {
		return nil, err
	}
	if answer == nil {
		return decisionEscalation(r), nil
	}
	if err = t.consumerDecisionWritable(ctx, r.Decision); err != nil {
		return nil, err
	}
	if r.Decision.ResolvedAt != nil {
		return nil, model.ErrConflict
	}
	expected := r.Decision.Revision
	r.Decision.Revision, err = model.GenerateID()
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	r.Decision.ResolvedAt = &now
	r.Decision.Answer, r.Decision.ResolvedBy = answer.Answer, answer.ResolvedBy
	if err = t.ReplaceTaskDecision(ctx, expected, r); err != nil {
		return nil, err
	}
	return decisionEscalation(r), nil
}

func (t *txStore) HasPreparedRun(ctx context.Context, root string) (bool, error) {
	var exists bool
	err := t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM human_decision_requests WHERE prepared_json IS NOT NULL AND weft_queue_root_matches(owner_root, ?))`, root).Scan(&exists)
	return exists, err
}

// Both verified lock owners retire their task lock after parking. Carry
// the generation through that single lock-only CAS, never across an edit.
func advanceParkedGeneration(ctx context.Context, q queueSQL, before, after *model.Task) error {
	if before.Status != model.TaskStatusEscalated || before.LockedBy == "" || after.LockedBy != "" || after.Status != before.Status {
		return nil
	}
	_, err := q.ExecContext(ctx, `UPDATE human_decision_requests SET parked_at=?,revision=revision+1
 WHERE subject_kind='run' AND task_id=? AND project_id=? AND parked_at=? AND state='pending' AND prepared_json IS NULL`, timefmt.Format(after.UpdatedAt), before.ID, before.ProjectID, timefmt.Format(before.UpdatedAt))
	return err
}
