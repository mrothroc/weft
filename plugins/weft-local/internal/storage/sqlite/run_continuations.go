package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type Continuation struct {
	RequestID, Stamp, Claim, AnswerDigest string
	Plan                                  daemonproto.ContinuationPlan
	Authorization                         daemonproto.ContinuationAuthorization
	Binding                               *daemonproto.ContinuationBinding
}

func SaveContinuation(ctx context.Context, tx storage.Store, c Continuation) error {
	q, err := completionSQL(tx)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(c.Plan)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `INSERT INTO run_continuations(request_id,predecessor,task_id,authorization,plan_json,task_stamp,claim,answer_digest) VALUES(?,?,?,?,?,?,?,?)`, c.RequestID, c.Plan.Source.Evidence.RunID, c.Plan.Source.TaskID, c.Authorization.Reference, string(raw), c.Stamp, c.Claim, c.AnswerDigest)
	return err
}
func BindContinuation(ctx context.Context, tx storage.Store, id string, b daemonproto.ContinuationBinding) error {
	q, err := completionSQL(tx)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	return runChanged(q.ExecContext(ctx, `UPDATE run_continuations SET target_run=?,binding_json=? WHERE request_id=? AND authorization=? AND predecessor=? AND target_run IS NULL`, b.RunID, string(raw), id, b.Authorization.Reference, b.Authorization.Predecessor))
}
func ReadContinuation(ctx context.Context, tx storage.Store, id, run string) (*Continuation, error) {
	q, err := completionSQL(tx)
	if err != nil {
		return nil, err
	}
	var c Continuation
	var plan, binding string
	err = q.QueryRowContext(ctx, `SELECT request_id,authorization,predecessor,plan_json,task_stamp,claim,answer_digest,coalesce(binding_json,'') FROM run_continuations WHERE request_id=? OR target_run=?`, id, run).Scan(&c.RequestID, &c.Authorization.Reference, &c.Authorization.Predecessor, &plan, &c.Stamp, &c.Claim, &c.AnswerDigest, &binding)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, model.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal([]byte(plan), &c.Plan); err != nil {
		return nil, err
	}
	c.Authorization.Revision = 1
	c.Authorization.PlanDigest, err = daemonproto.ContinuationPlanDigest(c.Plan)
	if err != nil {
		return nil, err
	}
	if binding != "" {
		if err = json.Unmarshal([]byte(binding), &c.Binding); err != nil {
			return nil, err
		}
		if c.Binding == nil || c.Binding.Authorization != c.Authorization || c.Binding.Placement != c.Plan.Placement || run != "" && run != c.Binding.RunID {
			return nil, model.ErrConflict
		}
	}
	return &c, nil
}
func (c *Continuation) Matches(run executor.RunBinding, task string) bool {
	return c.Binding != nil && c.Binding.RunID == run.RunID && c.Binding.ProviderKey == run.ProviderAdmissionKey && c.Binding.Placement == run.Placement && c.Authorization.Predecessor == run.PredecessorRunID && c.Plan.Source.TaskID == task
}
