package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	sqlite3 "modernc.org/sqlite/lib"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type decisionClaim struct {
	preparation, decision, namespace, root, task, revision, context, taskRevision, state string
	binding                                                                              []byte
}

func readDecisionClaim(ctx context.Context, t *txStore, preparation string) (c decisionClaim, err error) {

	err = t.tx.QueryRowContext(ctx, `SELECT decision_id,provider_namespace,repo_root,task_id,decision_revision,context_revision,task_revision,binding,state FROM decision_consumption_claims WHERE preparation_id=?`, preparation).Scan(&c.decision, &c.namespace, &c.root, &c.task, &c.revision, &c.context, &c.taskRevision, &c.binding, &c.state)
	if err == nil {
		c.preparation = preparation
	}
	return c, err
}
func decisionClaimError(err error) error {
	if isSQLiteError(err, sqlite3.SQLITE_CONSTRAINT_TRIGGER) && strings.Contains(err.Error(), "native_decision_claim") {
		return errors.Join(decisionConflict(), model.ErrConflict)
	}
	return err
}
func (t *txStore) validateDecisionReserve(ctx context.Context, p daemonproto.WorkSessionReserveParams) error {
	if id := p.Begin.Metadata["escalation_id"]; p.Begin.ExecutionSource == "redispatch" && id != "" {
		var held bool
		if err := t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM human_decision_requests WHERE task_id=? AND escalation_id=? AND (prepared_json IS NOT NULL OR state='answered'))`, p.Begin.TaskID, id).Scan(&held); err != nil {
			return err
		}
		if held {
			return lifecycleRefusal(daemonproto.ErrorKindSessionReserved)
		}
	}
	if !t.decisionMode {
		return nil
	}
	if p.Begin.ExecutionSource != "redispatch" {
		return nil
	}
	if err := daemonproto.ValidateDispatchSettlementReservation(p); err != nil {
		return err
	}
	if err := daemonproto.ValidateOutsideDecisionReservation(p); err != nil {
		return err
	}
	// Preserve the reservation contract's closed competing-owner refusal even
	// when the rival uses a root alias. No context or session effect is admitted.
	var held int
	if err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM decision_consumption_claims WHERE task_id=? AND state IN ('reserved','bound','accepted')`, p.Begin.TaskID).Scan(&held); err != nil {
		return err
	}
	if held != 0 {
		return lifecycleRefusal(daemonproto.ErrorKindSessionReserved)
	}
	m := p.Begin.Metadata
	selected := m["escalation_id"]
	if strings.HasPrefix(m[daemonproto.OutsideDecisionContextRevision], "latest:") {
		selected = ""
	}
	current, err := t.decisionContext(ctx, daemonproto.OutsideDecisionContextParams{Version: 1, ExpectedProviderNamespace: p.ExpectedProviderNamespace, RepoRoot: p.Begin.RepoRoot, EntityRef: p.Begin.TaskID, DecisionID: selected})
	if err != nil {
		return err
	}
	if !current.RedispatchEligible || current.ContextRevision != m[daemonproto.OutsideDecisionContextRevision] || len(current.Decisions) != 1 || current.Decisions[0].ID != m["escalation_id"] || current.Decisions[0].Revision != m["escalation_revision"] {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	return nil
}
func (t *txStore) claimDecisionReservation(ctx context.Context, p daemonproto.WorkSessionReserveParams) error {
	if !t.decisionMode || p.Begin.ExecutionSource != "redispatch" {
		return nil
	}
	task, err := t.GetTask(ctx, p.Begin.TaskID)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO decision_consumption_claims(preparation_id,decision_id,provider_namespace,repo_root,task_id,decision_revision,context_revision,task_revision,state) VALUES(?,?,?,?,?,?,?,?,'reserved')`, p.PreparationID, p.Begin.Metadata["escalation_id"], p.ExpectedProviderNamespace, p.Begin.RepoRoot, p.Begin.TaskID, p.Begin.Metadata["escalation_revision"], p.Begin.Metadata[daemonproto.OutsideDecisionContextRevision], timefmt.Format(task.UpdatedAt))
	return decisionConstraintError(err)
}
func (t *txStore) decisionReservationReplay(ctx context.Context, preparation, state string) error {
	c, err := readDecisionClaim(ctx, t, preparation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !t.decisionMode {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleRequired)
	}
	switch state {
	case "reserved", "bound":
		if c.state != state {
			return decisionConflict()
		}
	case "transferred":
		if c.state != "accepted" && c.state != "settled" {
			return decisionConflict()
		}
		return nil
	case "released", "abandoned":
		if c.state != "released" {
			return decisionConflict()
		}
		return nil
	}
	return t.checkDecisionClaim(ctx, c)
}
func (t *txStore) checkDecisionClaim(ctx context.Context, c decisionClaim) error {
	namespace, err := queueDedupNamespace(ctx, t.tx)
	if err != nil {
		return err
	}
	if c.namespace != namespace || c.root != t.projectRoot {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleNamespace)
	}
	task, err := t.GetTask(ctx, c.task)
	if err != nil {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	record, err := t.ReadTaskDecision(ctx, c.decision)
	if err != nil {
		return err
	}
	if timefmt.Format(task.UpdatedAt) != c.taskRevision || record.ProviderNamespace != c.namespace || record.RepoRoot != c.root || record.Decision.EntityRef != c.task || record.Decision.Revision != c.revision || record.Decision.ResolvedAt != nil {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	// Existing accepted receipt replay never reaches this new-effect predicate.
	// A retained claim without policy evidence cannot authorize a new effect.
	separator := strings.LastIndex(c.context, ":policy:")
	policy, e := t.decisionPolicyDigest(ctx, c.task)
	if e != nil || separator < 0 || c.context[separator+len(":policy:"):] != policy {
		return lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
	}
	return nil
}
func (t *txStore) decisionBinding(ctx context.Context, b daemonproto.DispatchLifecycleBinding) (decisionClaim, error) {
	c, err := readDecisionClaim(ctx, t, b.PreparationID)
	if errors.Is(err, sql.ErrNoRows) {
		if t.decisionMode && b.EscalationID != "" {
			return c, lifecycleRefusal(daemonproto.ErrorKindLifecycleRequired)
		}
		return c, nil
	}
	if err != nil {
		return c, err
	}
	if !t.decisionMode {
		return c, lifecycleRefusal(daemonproto.ErrorKindLifecycleRequired)
	}
	if c.task != b.TaskID || c.root != b.RepoRoot || c.decision != b.EscalationID {
		return c, decisionConflict()
	}
	if c.binding != nil {
		var original daemonproto.DispatchLifecycleBinding
		if err = json.Unmarshal(c.binding, &original); err != nil {
			return c, err
		}
		if original != b {
			return c, decisionConflict()
		}
	}
	return c, nil
}
func (t *txStore) bindDecisionClaim(ctx context.Context, b daemonproto.DispatchLifecycleBinding) error {
	c, err := t.decisionBinding(ctx, b)
	if err != nil || c.preparation == "" {
		return err
	}
	if c.state == "accepted" || c.state == "settled" || c.state == "released" {
		return nil
	}
	if err = t.checkDecisionClaim(ctx, c); err != nil {
		return err
	}
	raw, err := json.Marshal(b)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `UPDATE decision_consumption_claims SET binding=?,state='bound' WHERE preparation_id=? AND state IN ('reserved','bound')`, raw, b.PreparationID)
	return err
}
func (t *txStore) releaseDecisionClaim(ctx context.Context, preparation string) error {
	c, err := readDecisionClaim(ctx, t, preparation)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !t.decisionMode || c.state == "accepted" || c.state == "settled" {
		return decisionConflict()
	}
	_, err = t.tx.ExecContext(ctx, `UPDATE decision_consumption_claims SET state='released' WHERE preparation_id=? AND state IN ('reserved','bound','released')`, preparation)
	return err
}
func (t *txStore) decisionTaskMutation(ctx context.Context, p daemonproto.DispatchLifecycleApplyParams, mutate func(storage.Store) error) error {
	c, err := t.decisionBinding(ctx, p.Binding)
	if err != nil {
		return err
	}
	if c.preparation == "" {
		return mutate(t)
	}
	if c.state != "bound" {
		return decisionConflict()
	}
	if err = t.checkDecisionClaim(ctx, c); err != nil {
		return err
	}
	if err = t.withDecisionPermit(ctx, c, func() error { return mutate(t) }); err != nil {
		return err
	}
	task, err := t.GetTask(ctx, c.task)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `UPDATE decision_consumption_claims SET task_revision=? WHERE preparation_id=?`, timefmt.Format(task.UpdatedAt), c.preparation)
	return err
}
func (t *txStore) withDecisionPermit(ctx context.Context, c decisionClaim, fn func() error) (err error) {
	result, err := t.tx.ExecContext(ctx, `UPDATE decision_consumption_claims SET write_permit=1 WHERE preparation_id=? AND state IN ('reserved','bound','accepted') AND write_permit=0`, c.preparation)
	if err != nil {
		return err
	}
	if err = requireRowsAffected(result, "decision writer permit", model.ErrConflict); err != nil {
		return err
	}
	defer func() {
		_, e := t.tx.ExecContext(ctx, `UPDATE decision_consumption_claims SET write_permit=0 WHERE preparation_id=?`, c.preparation)
		err = errors.Join(err, e)
	}()
	return fn()
}
func (t *txStore) validateDecisionAcceptance(ctx context.Context, b daemonproto.DispatchLifecycleBinding, replay bool) error {
	c, err := t.decisionBinding(ctx, b)
	if err != nil || c.preparation == "" {
		return err
	}
	if replay {
		if c.state != "accepted" && c.state != "settled" {
			return decisionConflict()
		}
		return nil
	}
	if c.state != "bound" {
		return decisionConflict()
	}
	return t.checkDecisionClaim(ctx, c)
}
func (t *txStore) acceptDecisionClaim(ctx context.Context, b daemonproto.DispatchLifecycleBinding) error {
	c, err := t.decisionBinding(ctx, b)
	if err != nil || c.preparation == "" {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `UPDATE decision_consumption_claims SET state='accepted' WHERE preparation_id=? AND state='bound'`, c.preparation)
	return err
}
