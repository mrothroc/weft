package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// DecisionInventory reads native owner state from one transaction. It is not
// used by the legacy observation or pruning routes.
func (s *DecisionContextStore) DecisionInventory(ctx context.Context, p daemonproto.OutsideDecisionInventoryParams) (out daemonproto.OutsideDecisionInventoryResult, err error) {
	// The wire contract has no default. Refuse direct callers before opening a
	// transaction, independently of the strict public decoder below.
	if p.Limit <= 0 {
		return out, daemonproto.LifecycleInvalid("outside_decision_inventory_limit")
	}

	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeOutsideDecisionInventoryParams(raw)
	if err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		namespace, e := queueDedupNamespace(ctx, t.tx)
		if e != nil {
			return e
		}
		if namespace != p.ExpectedProviderNamespace || p.RepoRoot != t.projectRoot {
			return lifecycleRefusal(daemonproto.ErrorKindLifecycleNamespace)
		}
		query := `SELECT id FROM task_decisions WHERE provider_namespace=? AND repo_root=?`
		args := []any{namespace, p.RepoRoot}
		if p.EntityRef != "" {
			query += ` AND task_id=?`
			args = append(args, p.EntityRef)
		}
		query += ` ORDER BY id`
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
		out = daemonproto.OutsideDecisionInventoryResult{Version: 1, ProviderNamespace: namespace, RepoRoot: p.RepoRoot, EntityRef: p.EntityRef, Items: []daemonproto.OutsideDecisionView{}}
		all := []daemonproto.OutsideDecisionView{}
		for _, id := range ids {
			record, e := t.ReadTaskDecision(ctx, id)
			if e != nil {
				return e
			}
			d := record.Decision
			var state string
			e = t.tx.QueryRowContext(ctx, `SELECT state FROM decision_consumption_claims WHERE decision_id=? AND state IN ('reserved','bound','accepted','settled') ORDER BY rowid DESC LIMIT 1`, id).Scan(&state)
			if e != nil && !errors.Is(e, sql.ErrNoRows) {
				return e
			}
			if state == "bound" {
				state = "reserved"
			}
			if state != "" {
				d.ConsumptionState = state
			}
			all = append(all, d)
			if d.ResolvedAt == nil {
				out.PendingCount++
			}
			if id <= p.Cursor || p.Filter == "pending" && d.ResolvedAt != nil {
				continue
			}
			if len(out.Items) == p.Limit {
				out.NextCursor = out.Items[len(out.Items)-1].ID
				continue
			}
			out.Items = append(out.Items, d)
		}
		// Bind the token to all owner records, not only this page.
		body, e := json.Marshal(struct {
			Items []daemonproto.OutsideDecisionView `json:"items"`
		}{all})
		if e != nil {
			return e
		}
		out.SnapshotRevision, e = daemonproto.DispatchRequestDigest(body)
		return e
	})
	return out, err
}
