package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// DecisionContextStore is explicit inactive composition over the existing
// handle. It is not selected by any production opener or daemon registration.
type DecisionContextStore struct{ *SQLiteStore }

var _ storage.DecisionContextReader = (*DecisionContextStore)(nil)
var _ storage.Store = (*DecisionContextStore)(nil)

func (s *SQLiteStore) DecisionContextStore() *DecisionContextStore { return &DecisionContextStore{s} }

func (s *DecisionContextStore) Context(ctx context.Context, p daemonproto.OutsideDecisionContextParams) (out daemonproto.OutsideDecisionContextResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeOutsideDecisionContextParams(raw)
	if err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).decisionContext(ctx, p)
		return e
	})
	return out, err
}
func (t *txStore) decisionContext(ctx context.Context, p daemonproto.OutsideDecisionContextParams) (out daemonproto.OutsideDecisionContextResult, err error) {
	namespace, err := queueDedupNamespace(ctx, t.tx)
	if err != nil {
		return out, err
	}
	if namespace != p.ExpectedProviderNamespace || p.RepoRoot != t.projectRoot {
		return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleNamespace)
	}
	out = daemonproto.OutsideDecisionContextResult{Version: 1, ProviderNamespace: namespace, RepoRoot: p.RepoRoot, EntityRef: p.EntityRef, Entity: daemonproto.OutsideDecisionEntity{ID: p.EntityRef, Attributes: map[string]json.RawMessage{}}, Decisions: []daemonproto.OutsideDecisionView{}, RefusalReason: "task_missing"}
	task, err := t.GetTask(ctx, p.EntityRef)
	if err != nil && !errors.Is(err, model.ErrNotFound) {
		return out, err
	}
	if err == nil {
		out.EntityFound = true
		out.Entity.Status = string(task.Status)
		out.Entity.Revision = timefmt.Format(task.UpdatedAt)
		title, e := json.Marshal(task.Title)
		if e != nil {
			return out, e
		}
		out.Entity.Attributes["title"] = title
		attributes := map[string]string{"project_id": task.ProjectID, "release_id": task.ReleaseID}
		if task.ProjectID != "" {
			project, e := t.GetProject(ctx, task.ProjectID)
			if e != nil {
				return out, e
			}
			attributes["project_name"], attributes["process_name"] = project.Name, project.ProcessName
		}
		for key, value := range attributes {
			raw, e := json.Marshal(value)
			if e != nil {
				return out, e
			}
			out.Entity.Attributes[key] = raw
		}
		var id string
		query := `SELECT id FROM task_decisions WHERE provider_namespace=? AND repo_root=? AND task_id=?`
		args := []any{namespace, p.RepoRoot, p.EntityRef}
		if p.DecisionID != "" {
			query += ` AND id=?`
			args = append(args, p.DecisionID)
		} else {
			query += ` AND resolved_at IS NULL`
		}
		query += ` ORDER BY created_at DESC,tie_order DESC LIMIT 1`
		e = t.tx.QueryRowContext(ctx, query, args...).Scan(&id)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return out, e
		}
		out.RefusalReason = "no_pending_decision"
		if e == nil {
			record, e := t.ReadTaskDecision(ctx, id)
			if e != nil {
				return out, e
			}
			d := record.Decision
			var state string
			e = t.tx.QueryRowContext(ctx, `SELECT state FROM decision_consumption_claims WHERE decision_id=? AND state IN ('reserved','bound','accepted','settled') ORDER BY rowid DESC LIMIT 1`, d.ID).Scan(&state)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return out, e
			}
			switch state {
			case "reserved", "bound":
				d.ConsumptionState = "reserved"
			case "accepted", "settled":
				d.ConsumptionState = state
			}
			out.Decisions = append(out.Decisions, d)
			var taskClaims int
			if e = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM decision_consumption_claims WHERE task_id=? AND state IN ('reserved','bound','accepted')`, p.EntityRef).Scan(&taskClaims); e != nil {
				return out, e
			}
			switch {
			case d.ResolvedAt != nil:
				out.RefusalReason = "decision_resolved"
			case d.ConsumptionState != "unclaimed":
				out.RefusalReason = "decision_consumed"
			case task.Status != model.TaskStatusEscalated:
				out.RefusalReason = "not_escalated"
			case task.LockedBy != "" || task.ClaimedBy != "" || taskClaims != 0:
				out.RefusalReason = "task_held"
			default:
				out.RedispatchEligible = true
				out.RefusalReason = ""
			}
		}
	}
	// This digest is evidence, not a caller assertion: Reserve recomputes it
	// under the provider writer, including the policy version and eligibility.
	body, err := json.Marshal(struct {
		Policy  string                                   `json:"policy"`
		Context daemonproto.OutsideDecisionContextResult `json:"context"`
	}{"decision-context-policy-v1", out})
	if err != nil {
		return out, err
	}
	out.ContextRevision, err = daemonproto.DispatchRequestDigest(body)
	if err != nil {
		return out, err
	}
	if p.DecisionID == "" {
		out.ContextRevision = "latest:" + out.ContextRevision
	} else {
		out.ContextRevision = "explicit:" + out.ContextRevision
	}
	if out.EntityFound {
		policy, e := t.decisionPolicyDigest(ctx, p.EntityRef)
		if e != nil {
			return out, e
		}
		out.ContextRevision += ":policy:" + policy
	}
	return out, nil
}

// decisionPolicyDigest retains policy evidence separately from the task and
// consumption state that the reserved occurrence itself legitimately advances.
func (t *txStore) decisionPolicyDigest(ctx context.Context, taskID string) (string, error) {
	task, err := t.GetTask(ctx, taskID)
	if err != nil {
		return "", err
	}
	policy := struct{ ProjectID, ProcessName, ProjectRevision string }{ProjectID: task.ProjectID}
	if task.ProjectID != "" {
		project, e := t.GetProject(ctx, task.ProjectID)
		if e != nil {
			return "", e
		}
		policy.ProcessName, policy.ProjectRevision = project.ProcessName, timefmt.Format(project.UpdatedAt)
	}
	raw, err := json.Marshal(policy)
	if err != nil {
		return "", err
	}
	return daemonproto.DispatchRequestDigest(raw)
}
