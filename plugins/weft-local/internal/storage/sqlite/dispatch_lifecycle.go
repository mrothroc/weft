package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.DispatchLifecycleStore = (*SQLiteStore)(nil)

type dispatchHead struct {
	binding          daemonproto.DispatchLifecycleBinding
	handle           daemonproto.DispatchLifecycleHandle
	namespace, phase string
	ownsTask         bool
}

func lifecycleRefusal(kind string) error {
	return errors.Join(daemonproto.ErrorWithKind("CONFLICT", "dispatch lifecycle request refused", kind), model.ErrConflict)
}
func readDispatchHead(ctx context.Context, q querier, b daemonproto.DispatchLifecycleBinding) (h dispatchHead, err error) {
	row, e := readDispatchAuthority(ctx, q, submissionAuthority(b, daemonproto.DispatchLifecycleHandle{}, ""))
	if e != nil {
		return h, e
	}
	h.handle, h.namespace, h.phase, h.ownsTask = row.handle, row.namespace, row.phase, row.owns
	err = json.Unmarshal(row.binding, &h.binding)
	return h, err
}
func dispatchCurrent(ctx context.Context, t *txStore, p daemonproto.DispatchLifecycleReadParams) (dispatchHead, error) {
	h, err := dispatchCurrentAuthority(ctx, t, submissionAuthority(p.Binding, p.Handle, p.ExpectedProviderNamespace))
	return dispatchHead{binding: p.Binding, handle: h.handle, namespace: h.namespace, phase: h.phase, ownsTask: h.owns}, err
}
func dispatchReceipts(ctx context.Context, q querier, b daemonproto.DispatchLifecycleBinding) (receipts []daemonproto.DispatchLifecycleReceipt, err error) {
	receipts = []daemonproto.DispatchLifecycleReceipt{}
	rows, err := q.QueryContext(ctx, `SELECT receipt FROM dispatch_lifecycle_receipts WHERE authority_kind='submission' AND authority_id=? AND authority_scope=? AND operation_key=? AND run_id=? AND effect_kind IN ('reopen','restore','abandon','seal_rejected','acceptance') ORDER BY effect_kind`, b.AuthorityID, b.Scope, b.AdmissionKey, b.RunID)
	if err != nil {
		return nil, err
	}
	defer func() {
		if e := rows.Close(); err == nil {
			err = e
		}
	}()
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		var r daemonproto.DispatchLifecycleReceipt
		r, err = daemonproto.DecodeDispatchLifecycleReceipt(raw)
		if err != nil {
			return nil, err
		}
		receipts = append(receipts, r)
	}
	return receipts, rows.Err()
}

type schedulerSnapshot struct {
	daemonproto.DispatchLifecycleReadResult
	schedulerTransfer *daemonproto.SchedulerDispatchTransferReceipt
}

func (t *txStore) dispatchSnapshot(ctx context.Context, h dispatchHead) (schedulerSnapshot, error) {
	r := schedulerSnapshot{DispatchLifecycleReadResult: daemonproto.DispatchLifecycleReadResult{Version: 1, Binding: h.binding, Handle: h.handle, ProviderNamespace: h.namespace, Phase: h.phase}}
	var err error
	r.Receipts, err = dispatchReceipts(ctx, t.tx, h.binding)
	if err != nil {
		return r, err
	}
	var origin []byte
	if err = t.tx.QueryRowContext(ctx, `SELECT scheduler_origin FROM dispatch_lifecycle_handles WHERE authority_kind='submission' AND run_id=?`, h.binding.RunID).Scan(&origin); err != nil {
		return r, err
	}
	if len(origin) > 0 {
		transfer, e := daemonproto.DecodeSchedulerDispatchTransferReceipt(origin)
		if e != nil {
			return r, e
		}
		if transfer.Binding != h.binding || transfer.Origin.ProviderNamespace != h.namespace {
			return r, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
		}
		r.schedulerTransfer = &transfer
	}
	raw, err := json.Marshal(r)
	if err != nil {
		return r, err
	}
	decoded, err := daemonproto.DecodeDispatchLifecycleReadResult(raw)
	r.DispatchLifecycleReadResult = decoded
	return r, err
}
func (s *SQLiteStore) ReadDispatchLifecycle(ctx context.Context, p daemonproto.DispatchLifecycleReadParams) (out daemonproto.DispatchLifecycleReadResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	if _, err = daemonproto.DecodeDispatchLifecycleReadParams(raw); err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		t := store.(*txStore)
		h, e := dispatchCurrent(ctx, t, p)
		if e != nil {
			return e
		}
		snapshot, e := t.dispatchSnapshot(ctx, h)
		out = snapshot.DispatchLifecycleReadResult
		return e
	})
	return out, err
}
func (s *SQLiteStore) OpenDispatchLifecycle(ctx context.Context, p daemonproto.DispatchLifecycleOpenParams) (out daemonproto.DispatchLifecycleOpenResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	if _, err = daemonproto.DecodeDispatchLifecycleOpenParams(raw); err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).openDispatchLifecycle(ctx, p)
		return e
	})
	return out, err
}
func (t *txStore) openDispatchLifecycle(ctx context.Context, p daemonproto.DispatchLifecycleOpenParams) (out daemonproto.DispatchLifecycleOpenResult, err error) {
	if err = dispatchReservationWriter(ctx, t.tx, p.ExpectedProviderNamespace); err != nil {
		return out, err
	}
	if _, err = t.decisionBinding(ctx, p.Binding); err != nil {
		return out, err
	}
	prior, e := readDispatchHead(ctx, t.tx, p.Binding)
	exists := !errors.Is(e, sql.ErrNoRows)
	if e != nil && exists {
		return out, e
	}
	generation, _ := strconv.ParseInt(p.Generation, 10, 64)
	same := exists && prior.binding == p.Binding
	if exists {
		old, _ := strconv.ParseInt(prior.handle.Generation, 10, 64)
		if generation < old || generation == old && (!same || prior.handle.ClaimID != p.ClaimID) {
			return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
		}
		if !same {

			var history int
			if err = t.tx.QueryRowContext(ctx, `SELECT count(*) FROM dispatch_lifecycle_receipts WHERE authority_kind='submission' AND authority_id=? AND authority_scope=? AND operation_key=? AND run_id=?`, p.Binding.AuthorityID, p.Binding.Scope, p.Binding.AdmissionKey, p.Binding.RunID).Scan(&history); err != nil {
				return out, err
			}
			if history != 0 {
				return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleFenced)
			}
			if prior.phase != "rejected" || prior.ownsTask || prior.binding.TaskID != p.Binding.TaskID || prior.binding.EscalationID != p.Binding.EscalationID || prior.binding.RepoRoot != p.Binding.RepoRoot {
				return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
			if _, err = t.dispatchSnapshot(ctx, prior); err != nil {
				return out, err
			}
		}
	}
	reservation, _, err := readDispatchReservation(ctx, t.tx, p.Binding.PreparationID)
	if err != nil {
		return out, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	var task, root string
	if err = t.tx.QueryRowContext(ctx, `SELECT task_id,repo_root FROM dispatch_session_reservations WHERE preparation_id=?`, p.Binding.PreparationID).Scan(&task, &root); err != nil {
		return out, err
	}
	if reservation.SessionID != p.Binding.SessionID || reservation.OwnershipToken != p.OwnershipToken || reservation.ProviderNamespace != p.ExpectedProviderNamespace || task != p.Binding.TaskID || root != p.Binding.RepoRoot {
		return out, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
	}
	terminal := same && (prior.phase == "rejected" || prior.phase == "accepted")
	if terminal {
		expected := "abandoned"
		if prior.phase == "accepted" {
			expected = "transferred"
		}
		if reservation.State != expected || reservation.RunID == nil || *reservation.RunID != p.Binding.RunID {
			return out, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
		}
		snapshot, e := t.dispatchSnapshot(ctx, prior)
		if e != nil {
			return out, e
		}
		if expected == "abandoned" {
			matched := false
			for _, r := range snapshot.Receipts {
				if r.Kind == "abandon" && reservation.AbandonEffectID != nil && r.EffectID == *reservation.AbandonEffectID {
					matched = true
				}
			}
			if !matched {
				return out, lifecycleRefusal(daemonproto.ErrorKindLifecycleConflict)
			}
		}
	} else {
		boundToCandidate := same && reservation.State == "bound" && reservation.RunID != nil && *reservation.RunID == p.Binding.RunID
		if reservation.State != "reserved" && !boundToCandidate {
			return out, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
		}
		session, e := t.GetWorkSession(ctx, p.Binding.SessionID)
		if e != nil || session.Status != "active" || session.TaskID != task || session.RepoRoot != root {
			return out, lifecycleRefusal(daemonproto.ErrorKindSessionOwnership)
		}
	}
	if same && p.Generation == prior.handle.Generation {
		if err = t.bindDecisionClaim(ctx, p.Binding); err != nil {
			return out, err
		}
		return daemonproto.DispatchLifecycleOpenResult{Version: 1, Binding: p.Binding, Handle: prior.handle, ProviderNamespace: prior.namespace}, nil
	}
	token := uuid.NewString()
	phase := "open"
	owns := false
	if same {
		phase, owns = prior.phase, prior.ownsTask
	}
	binding, _ := json.Marshal(p.Binding)
	digest, e := daemonproto.DispatchRequestDigest(binding)
	if e != nil {
		return out, e
	}
	now := formatTime(time.Now())
	_, err = t.tx.ExecContext(ctx, `INSERT INTO dispatch_lifecycle_handles(authority_id,authority_scope,operation_key,generation,claim_id,handle_token,binding,binding_digest,run_id,provider_namespace,task_id,owns_task,phase,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?) ON CONFLICT(authority_kind,authority_id,authority_scope,operation_key) DO UPDATE SET generation=excluded.generation,claim_id=excluded.claim_id,handle_token=excluded.handle_token,binding=excluded.binding,binding_digest=excluded.binding_digest,run_id=excluded.run_id,provider_namespace=excluded.provider_namespace,task_id=excluded.task_id,owns_task=excluded.owns_task,phase=excluded.phase,updated_at=excluded.updated_at,scheduler_origin=CASE WHEN ? THEN scheduler_origin ELSE NULL END`, p.Binding.AuthorityID, p.Binding.Scope, p.Binding.AdmissionKey, generation, p.ClaimID, token, binding, digest, p.Binding.RunID, p.ExpectedProviderNamespace, p.Binding.TaskID, owns, phase, now, same)
	if err != nil {
		return out, err
	}
	if reservation.State == "reserved" {
		_, err = t.tx.ExecContext(ctx, `UPDATE dispatch_session_reservations SET state='bound',run_id=?,updated_at=? WHERE preparation_id=? AND state='reserved'`, p.Binding.RunID, now, p.Binding.PreparationID)
		if err != nil {
			return out, err
		}
	}
	if err = t.bindDecisionClaim(ctx, p.Binding); err != nil {
		return out, err
	}
	return daemonproto.DispatchLifecycleOpenResult{Version: 1, Binding: p.Binding, Handle: daemonproto.DispatchLifecycleHandle{Generation: p.Generation, ClaimID: p.ClaimID, Token: token}, ProviderNamespace: p.ExpectedProviderNamespace}, nil
}
