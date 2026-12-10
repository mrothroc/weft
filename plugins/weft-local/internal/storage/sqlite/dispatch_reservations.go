package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

var _ storage.DispatchSessionReservationStore = (*SQLiteStore)(nil)
var _ storage.DispatchSessionReservationStore = (*txStore)(nil)

// Error text and formatting contain only a closed classifier, never bearer data.
type DispatchReservationError struct{ kind string }

func (e *DispatchReservationError) Error() string {
	return "dispatch session reservation refused: " + e.kind
}
func (e *DispatchReservationError) Reason() string       { return e.kind }
func (e *DispatchReservationError) Is(target error) bool { return target == model.ErrConflict }
func (e *DispatchReservationError) GoString() string     { return e.Error() }
func reservationConflict(kind string) error              { return &DispatchReservationError{kind: kind} }

func (s *SQLiteStore) ReserveDispatchSession(ctx context.Context, p daemonproto.WorkSessionReserveParams) (out daemonproto.WorkSessionReserveResult, err error) {
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(storage.DispatchSessionReservationStore).ReserveDispatchSession(ctx, p)
		return e
	})
	return out, err
}
func (s *SQLiteStore) ReleaseDispatchSession(ctx context.Context, p daemonproto.WorkSessionReleaseParams) (out daemonproto.WorkSessionReleaseResult, err error) {
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(storage.DispatchSessionReservationStore).ReleaseDispatchSession(ctx, p)
		return e
	})
	return out, err
}
func dispatchReservationWriter(ctx context.Context, q querier, expected string) error {
	if _, err := q.ExecContext(ctx, `UPDATE dispatch_session_reservations SET updated_at=updated_at WHERE 0`); err != nil {
		return err
	}
	namespace, err := queueDedupNamespace(ctx, q)
	if err != nil {
		return err
	}
	if expected != "" && namespace != expected {
		return reservationConflict(daemonproto.ErrorKindLifecycleNamespace)
	}
	return nil
}
func readDispatchReservation(ctx context.Context, q querier, id string) (out daemonproto.WorkSessionReserveResult, digest string, err error) {
	var kind string
	if err = q.QueryRowContext(ctx, "SELECT reservation_kind FROM dispatch_session_reservations WHERE preparation_id=?", id).Scan(&kind); err != nil {
		return out, "", err
	}
	if kind != "work_session" {
		return out, "", reservationConflict(daemonproto.ErrorKindLifecycleConflict)
	}
	var run, abandon sql.NullString
	out.Version = daemonproto.DispatchLifecycleVersion
	err = q.QueryRowContext(ctx, `SELECT preparation_id,provider_namespace,session_id,ownership_token,state,run_id,abandon_effect_id,request_digest FROM dispatch_session_reservations WHERE preparation_id=? AND reservation_kind='work_session'`, id).Scan(&out.PreparationID, &out.ProviderNamespace, &out.SessionID, &out.OwnershipToken, &out.State, &run, &abandon, &digest)
	if run.Valid {
		out.RunID = &run.String
	}
	if abandon.Valid {
		out.AbandonEffectID = &abandon.String
	}
	return out, digest, err
}
func (t *txStore) ReserveDispatchSession(ctx context.Context, p daemonproto.WorkSessionReserveParams) (daemonproto.WorkSessionReserveResult, error) {
	return t.reserveDispatchSession(ctx, p, nil)
}
func (t *txStore) reserveDispatchSession(ctx context.Context, p daemonproto.WorkSessionReserveParams, selection *daemonproto.SchedulerDispatchSelection) (daemonproto.WorkSessionReserveResult, error) {
	var empty daemonproto.WorkSessionReserveResult
	raw, err := json.Marshal(p)
	if selection != nil {
		raw, err = json.Marshal(daemonproto.SchedulerDispatchPreparation{Version: p.Version, PreparationID: p.PreparationID, ExpectedProviderNamespace: p.ExpectedProviderNamespace, Begin: p.Begin, Scheduler: selection})
	}
	if err != nil {
		return empty, err
	}
	if !daemonproto.ValidateLifecycle(p) {
		err = daemonproto.LifecycleInvalid("reservation")
		return empty, err
	}
	if err = dispatchReservationWriter(ctx, t.tx, p.ExpectedProviderNamespace); err != nil {
		return empty, err
	}
	digest, err := daemonproto.DispatchRequestDigest(raw)
	if err != nil {
		return empty, err
	}
	prior, priorDigest, err := readDispatchReservation(ctx, t.tx, p.PreparationID)
	if err == nil {
		if priorDigest != digest {
			return empty, reservationConflict(daemonproto.ErrorKindLifecycleConflict)
		}
		if err = t.decisionReservationReplay(ctx, p.PreparationID, prior.State); err != nil {
			return empty, err
		}
		return prior, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return empty, err
	}
	if err = t.validateDecisionReserve(ctx, p); err != nil {
		return empty, err
	}
	if _, err = t.GetTask(ctx, p.Begin.TaskID); err != nil {
		return empty, err
	}
	var source *dispatchAuthority
	sourceID := ""
	if selection != nil {
		if err = t.validateSchedulerSelection(ctx, *selection, "", time.Now().UTC()); err != nil {
			return empty, err
		}
		a := executionAuthority(selection.Source)
		source = &a
		sourceID = selection.Source.AcquisitionID
	}
	var held int
	err = t.tx.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM dispatch_session_reservations WHERE task_id=? AND repo_root=? AND state IN ('reserved','bound'))+
 (SELECT count(*) FROM work_sessions WHERE task_id=? AND repo_root=? AND status='active' AND execution_source IN ('daemon.enqueue','daemon.redispatch','daemon.worker'))+
 (SELECT count(*) FROM task_queue WHERE task_id=? AND status IN ('pending','leased'))+
 (SELECT count(*) FROM task_completion_locks WHERE task_id=?)+
 (SELECT count(*) FROM adhoc_task_guards WHERE task_id=?)+
 (SELECT count(*) FROM dispatch_lifecycle_handles WHERE authority_kind='task_execution' AND task_id=? AND `+dispatchTaskHeldSQL("")+` AND acquisition_id<>?)+
 (SELECT count(*) FROM tasks WHERE id=? AND COALESCE(locked_by,'')<>'')`, p.Begin.TaskID, p.Begin.RepoRoot, p.Begin.TaskID, p.Begin.RepoRoot, p.Begin.TaskID, p.Begin.TaskID, p.Begin.TaskID, p.Begin.TaskID, sourceID, p.Begin.TaskID).Scan(&held)
	if err != nil {
		return empty, err
	}
	if held != 0 {
		return empty, reservationConflict(daemonproto.ErrorKindSessionReserved)
	}
	// The serialized reservation checks above admitted this exact slot. Scope
	// only its session insertion; another submission may still own the task.
	executionSource := "daemon." + p.Begin.ExecutionSource
	if selection != nil {
		executionSource = "daemon.scheduler"
	}
	ws, err := func() (*model.WorkSession, error) {
		prior := t.dispatchMutation
		t.dispatchMutation = &dispatchMutationProof{reservation: &dispatchReservationScope{task: p.Begin.TaskID, root: p.Begin.RepoRoot, source: source}}
		defer func() { t.dispatchMutation = prior }()
		return t.BeginWorkSession(ctx, model.BeginWorkSession{TaskID: p.Begin.TaskID, RepoRoot: p.Begin.RepoRoot, AgentID: p.Begin.AgentID, ExecutionSource: executionSource, ReleaseID: p.Begin.ReleaseID, Metadata: dispatchMetadata(p.Begin.Metadata)})
	}()
	if err != nil {
		return empty, err
	}
	token := uuid.NewString()
	now := formatTime(time.Now())
	_, err = t.tx.ExecContext(ctx, `INSERT INTO dispatch_session_reservations(preparation_id,request_digest,request,provider_namespace,task_id,repo_root,session_id,ownership_token,state,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,'reserved',?,?)`, p.PreparationID, digest, raw, p.ExpectedProviderNamespace, p.Begin.TaskID, p.Begin.RepoRoot, ws.ID, token, now, now)
	if err != nil {
		return empty, err
	}
	if err = t.claimDecisionReservation(ctx, p); err != nil {
		return empty, err
	}
	return daemonproto.WorkSessionReserveResult{Version: daemonproto.DispatchLifecycleVersion, PreparationID: p.PreparationID, ProviderNamespace: p.ExpectedProviderNamespace, SessionID: ws.ID, OwnershipToken: token, State: "reserved"}, nil
}
func (t *txStore) ReleaseDispatchSession(ctx context.Context, p daemonproto.WorkSessionReleaseParams) (daemonproto.WorkSessionReleaseResult, error) {
	var empty daemonproto.WorkSessionReleaseResult
	raw, err := json.Marshal(p)
	if err != nil {
		return empty, err
	}
	if _, err = daemonproto.DecodeWorkSessionReleaseParams(raw); err != nil {
		return empty, err
	}
	if err = dispatchReservationWriter(ctx, t.tx, p.ExpectedProviderNamespace); err != nil {
		return empty, err
	}
	prior, _, err := readDispatchReservation(ctx, t.tx, p.PreparationID)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, reservationConflict(daemonproto.ErrorKindSessionOwnership)
	}
	if err != nil {
		return empty, err
	}
	if prior.SessionID != p.SessionID || prior.OwnershipToken != p.OwnershipToken {
		return empty, reservationConflict(daemonproto.ErrorKindSessionOwnership)
	}
	if err = t.releaseDecisionClaim(ctx, p.PreparationID); err != nil {
		return empty, err
	}
	if prior.State != "reserved" && prior.State != "released" {
		return empty, reservationConflict(daemonproto.ErrorKindSessionOwnership)
	}
	if prior.State == "reserved" {
		result, err := t.tx.ExecContext(ctx, `UPDATE dispatch_session_reservations SET state='released',updated_at=? WHERE preparation_id=? AND session_id=? AND ownership_token=? AND state='reserved'`, formatTime(time.Now()), p.PreparationID, p.SessionID, p.OwnershipToken)
		if err != nil {
			return empty, err
		}
		if err = requireRowsAffected(result, "release dispatch reservation", model.ErrConflict); err != nil {
			return empty, err
		}
		if _, err = t.EndWorkSession(ctx, p.SessionID, model.EndWorkSession{Status: model.WorkSessionStatusAbandoned, Metadata: map[string]string{"terminal_reason": "preparation_released"}}); err != nil {
			return empty, err
		}
	}
	return daemonproto.WorkSessionReleaseResult{Version: daemonproto.DispatchLifecycleVersion, PreparationID: p.PreparationID, SessionID: p.SessionID, ProviderNamespace: p.ExpectedProviderNamespace, State: "released"}, nil
}

func (s *SQLiteStore) reserveSchedulerDispatchSession(ctx context.Context, p daemonproto.SchedulerDispatchPreparation) (out daemonproto.WorkSessionReserveResult, err error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return out, err
	}
	p, err = daemonproto.DecodeSchedulerDispatchPreparation(raw)
	if err != nil {
		return out, err
	}
	err = s.ownTx(ctx, func(store storage.Store) error {
		var e error
		out, e = store.(*txStore).reserveDispatchSession(ctx, p.Reservation(), p.Scheduler)
		return e
	})
	return out, err
}

// Retained request blobs use the scoped envelope only for scheduler ownership.
func decodeDispatchReservation(raw json.RawMessage) (daemonproto.SchedulerDispatchPreparation, error) {
	if p, err := daemonproto.DecodeSchedulerDispatchPreparation(raw); err == nil {
		return p, nil
	}
	p, err := daemonproto.DecodeWorkSessionReserveParams(raw)
	return daemonproto.SchedulerDispatchPreparation{Version: p.Version, PreparationID: p.PreparationID, ExpectedProviderNamespace: p.ExpectedProviderNamespace, Begin: p.Begin}, err
}
