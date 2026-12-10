package sqlite

import (
	"context"
	"encoding/json"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

type decisionSettlementBackend struct{ store *DecisionContextStore }

var _ daemonproto.DispatchSettlementBackend = (*decisionSettlementBackend)(nil)

// SettlementBackend is explicit inactive composition. Production registration
// continues using its existing owner until the complete ownership cutover.
func (s *DecisionContextStore) SettlementBackend() daemonproto.DispatchSettlementBackend {
	return &decisionSettlementBackend{store: s}
}
func (s *decisionSettlementBackend) Contract(ctx context.Context) (daemonproto.DispatchSettlementContractResult, error) {
	life, err := s.store.DispatchAcceptanceContract(ctx)
	if err != nil {
		return daemonproto.DispatchSettlementContractResult{}, err
	}
	return daemonproto.DispatchSettlementContractResult{Version: 1, Contract: daemonproto.DispatchSettlementContract, ProviderNamespace: life.ProviderNamespace, LifecycleContract: daemonproto.DispatchLifecycleContract, Atomicity: "resolution-and-receipt-v1", Claim: "exclusive-escalation-consumption-v1", Retention: "authority-lifetime", Methods: daemonproto.DispatchSettlementMethods()}, nil
}
func (s *decisionSettlementBackend) ListPending(ctx context.Context, p daemonproto.DispatchSettlementPendingParams) (out daemonproto.DispatchSettlementPendingResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeDispatchSettlementPendingParams(raw)
	if err != nil {
		return out, err
	}
	err = s.store.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		namespace, e := queueDedupNamespace(ctx, t.tx)
		if e != nil {
			return e
		}
		if namespace != p.ExpectedProviderNamespace || p.RepoRoot != t.projectRoot {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleNamespace)
		}
		out = daemonproto.DispatchSettlementPendingResult{Version: 1, ProviderNamespace: namespace, RepoRoot: p.RepoRoot, TaskID: p.TaskID, Escalations: []daemonproto.DispatchPendingEscalation{}}
		query := `SELECT id FROM task_decisions WHERE provider_namespace=? AND repo_root=? AND resolved_at IS NULL`
		args := []any{namespace, p.RepoRoot}
		if p.TaskID != "" {
			query += ` AND task_id=?`
			args = append(args, p.TaskID)
		}
		query += ` ORDER BY created_at DESC,tie_order DESC`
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
			record, e := t.ReadTaskDecision(ctx, id)
			if e != nil {
				return e
			}
			d := record.Decision
			out.Escalations = append(out.Escalations, daemonproto.DispatchPendingEscalation{ID: d.ID, TaskID: d.EntityRef, Revision: d.Revision, Question: d.Question, Options: d.Options, Metadata: d.Metadata, CreatedAt: d.CreatedAt, ExecutorName: d.ExecutorName, ContextSummary: d.ContextSummary, WorktreePath: d.WorktreePath})
		}
		return nil
	})
	return out, err
}
func (s *decisionSettlementBackend) Read(ctx context.Context, p daemonproto.DispatchLifecycleReadParams) (out daemonproto.DispatchSettlementReadResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeDispatchLifecycleReadParams(raw)
	if err != nil {
		return out, err
	}
	err = s.store.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		head, claim, e := t.settlementAuthority(ctx, p)
		if e != nil {
			return e
		}
		out.Version = 1
		snapshot, e := t.dispatchSnapshot(ctx, head)
		out.Lifecycle = snapshot.DispatchLifecycleReadResult
		if e != nil {
			return e
		}
		// Accepted ownership is checked even when no resolution receipt exists.
		var acceptance daemonproto.DispatchLifecycleReceipt
		if head.phase == "accepted" {
			acceptance, e = t.settlementAcceptance(ctx, head, claim)
			if e != nil {
				return e
			}
		}
		out.Receipts, e = t.decisionSettlementReceipts(ctx, p.Binding)
		if e != nil {
			return e
		}
		if len(out.Receipts) > 1 || (head.phase == "accepted" && (claim.state == "settled") != (len(out.Receipts) == 1)) {
			return decisionConflict()
		}
		for _, r := range out.Receipts {
			if claim.state != "settled" || !settlementMatchesAcceptance(r.Command, acceptance) || r.Command.EscalationRevision != claim.revision {
				return decisionConflict()
			}
		}
		return nil
	})
	return out, err
}
func (s *decisionSettlementBackend) Apply(ctx context.Context, p daemonproto.DispatchSettlementApplyParams) (out daemonproto.DispatchSettlementApplyResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeDispatchSettlementApplyParams(raw)
	if err != nil {
		return out, err
	}
	err = s.store.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		receipt, e := t.applyDecisionSettlement(ctx, p)
		if e != nil {
			return e
		}
		out = daemonproto.DispatchSettlementApplyResult{Version: 1, Binding: p.Binding, Handle: p.Handle, ProviderNamespace: p.ExpectedProviderNamespace, Receipt: receipt}
		return nil
	})
	return out, err
}
