package admissionstore

import (
	"context"
	"encoding/json"
	"errors"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

// UnfinishedPreparations finds original intent by occurrence or routing slot.
// It is read-only and never creates a missing daemon database.
func (s *Store) UnfinishedPreparations(ctx context.Context, scope, kind, key, task, root string) ([]daemonproto.SchedulerDispatchPreparation, error) {
	return s.unfinishedPreparations(ctx, scope, kind, "((authority_scope=? AND operation_key=?) OR (task_id=? AND repo_root=?))", key, task, root)
}

// MatchingUnfinishedPreparations limits refusal-time recovery to the same
// operation. Without an explicit key only an exact stored-task retry matches.
func (s *Store) MatchingUnfinishedPreparations(ctx context.Context, c Candidate, explicitKey bool, task, root string) ([]daemonproto.SchedulerDispatchPreparation, error) {
	if explicitKey {
		return s.unfinishedPreparations(ctx, c.Scope, c.Kind, "(authority_scope=? AND operation_key=? AND input_digest=?)", c.Key, c.Digest)
	}
	if task == "" {
		return nil, nil
	}
	return s.unfinishedPreparations(ctx, c.Scope, c.Kind, "(authority_scope=? AND task_id=? AND repo_root=? AND input_digest=?)", task, root, c.Digest)
}

func (s *Store) unfinishedPreparations(ctx context.Context, scope, kind, match string, args ...any) (out []daemonproto.SchedulerDispatchPreparation, err error) {
	db, err := s.open(ctx, false)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	var exists int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='dispatch_preparations'").Scan(&exists); err != nil || exists == 0 {
		return nil, err
	}
	authority, err := readAuthority(ctx, db)
	if err != nil {
		return nil, err
	}
	args = append([]any{scopedAuthority(authority, scope, kind)}, args...)
	rows, err := db.QueryContext(ctx, `SELECT preparation_id,namespace,begin_request FROM dispatch_preparations WHERE phase IN ('intent','reserved','release_pending') AND `+match+` ORDER BY created_at,preparation_id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var p daemonproto.SchedulerDispatchPreparation
		var begin []byte
		p.Version = 1
		if err = rows.Scan(&p.PreparationID, &p.ExpectedProviderNamespace, &begin); err != nil {
			return nil, err
		}
		if p, err = decodePreparationRequest(p.PreparationID, p.ExpectedProviderNamespace, begin); err != nil {
			return nil, ErrConflict
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func decodePreparationRequest(id, namespace string, raw json.RawMessage) (daemonproto.SchedulerDispatchPreparation, error) {
	if p, err := daemonproto.DecodeSchedulerDispatchPreparation(raw); err == nil {
		if p.Scheduler == nil || p.PreparationID != id || p.ExpectedProviderNamespace != namespace {
			return p, ErrConflict
		}
		return p, nil
	}
	begin, err := daemonproto.DecodeLifecycle[daemonproto.DispatchSessionBegin](raw, nil)
	if err != nil || begin.ExecutionSource == "scheduler" {
		return daemonproto.SchedulerDispatchPreparation{}, ErrConflict
	}
	p := daemonproto.SchedulerDispatchPreparation{Version: 1, PreparationID: id, ExpectedProviderNamespace: namespace, Begin: begin}
	encoded, err := json.Marshal(p.Reservation())
	if err != nil {
		return p, err
	}
	ordinary, err := daemonproto.DecodeWorkSessionReserveParams(encoded)
	return daemonproto.SchedulerDispatchPreparation{Version: ordinary.Version, PreparationID: ordinary.PreparationID, ExpectedProviderNamespace: ordinary.ExpectedProviderNamespace, Begin: ordinary.Begin}, err
}

// ErrPreparationUnreserved reports an intent whose provider reserve never
// recorded a session or ownership token, so there is no release authority yet.
// The reserve may still have taken effect; recovery replays the same intent.
var ErrPreparationUnreserved = errors.New("dispatch preparation has no recorded reservation to release")

// PreparationRelease returns only the original conditional release authority.
// Published reservations cannot acquire preliminary cleanup authority.
func (s *Store) PreparationRelease(ctx context.Context, id string) (out daemonproto.WorkSessionReleaseParams, phase string, err error) {
	db, err := s.open(ctx, false)
	if err != nil {
		return out, "", err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	p, err := readPreparation(ctx, db, id)
	if err != nil {
		return out, "", err
	}
	if p.phase == "published" {
		return out, p.phase, nil
	}
	if p.phase == "intent" && (p.session == "" || p.token == "") {
		return out, p.phase, ErrPreparationUnreserved
	}
	out = daemonproto.WorkSessionReleaseParams{Version: 1, PreparationID: p.id, SessionID: p.session, OwnershipToken: p.token, ExpectedProviderNamespace: p.namespace}
	raw, e := json.Marshal(out)
	if e != nil {
		return daemonproto.WorkSessionReleaseParams{}, p.phase, ErrConflict
	}
	if _, e = daemonproto.DecodeWorkSessionReleaseParams(raw); e != nil {
		return daemonproto.WorkSessionReleaseParams{}, p.phase, ErrConflict
	}
	return out, p.phase, nil
}
