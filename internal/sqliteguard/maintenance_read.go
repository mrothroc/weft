package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strconv"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

type ownerQuery interface {
	rowQuery
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (o *Owner) sessionReader(ctx context.Context) (*sql.DB, error) {
	source := o.config.SourcePath
	if source == "" {
		var seq int
		var name string
		if e := o.db.QueryRowContext(OwnerReadContext(ctx), `PRAGMA database_list`).Scan(&seq, &name, &source); e != nil {
			return nil, e
		}
	}
	if !filepath.IsAbs(source) || filepath.Clean(source) != source {
		return nil, ErrConflict
	}
	db, e := sql.Open("sqlite", sqliteuri.File(source, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	if e = db.PingContext(ctx); e != nil {
		return nil, errors.Join(e, db.Close())
	}
	return db, nil
}

// ReadSession is an existing-only, query-only observation in one snapshot.
// It validates scope and retained evidence, but never invokes effect authority,
// initializes a session, issues an epoch, repairs a checkpoint or writes an audit.
// The owner adapter authenticates the observed OS principal before calling it.
func (o *Owner) ReadSession(ctx context.Context, p public.MaintenanceRequest) (public.MaintenanceResult, error) {
	return o.readSession(ctx, p, nil)
}
func (o *Owner) readSession(ctx context.Context, p public.MaintenanceRequest, observed func()) (out public.MaintenanceResult, err error) {
	if _, err = public.EncodeMaintenanceParams(public.MethodMaintenanceSessionState, p); err != nil {
		return
	}
	if p.Prepare {
		return out, ErrConflict
	}
	db, err := o.sessionReader(ctx)
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, err
	}
	defer func() {
		e := tx.Rollback()
		if !errors.Is(e, sql.ErrTxDone) {
			err = errors.Join(err, e)
		}
	}()
	s, err := o.read(ctx, tx)
	if err != nil {
		return out, err
	}
	if !historicalSessionMatches(s, p.Session) {
		return out, ErrConflict
	}
	if observed != nil {
		observed()
	}
	heads, err := o.metadataHeads(ctx, tx, s)
	if err != nil {
		return out, err
	}
	out = sessionResult(s, p)
	if p.OperationID != "" {
		original, e := o.loadOperation(ctx, tx, s, p.OperationID)
		if e != nil && !errors.Is(e, sql.ErrNoRows) {
			return out, e
		}
		if e == nil {
			out = original.Result
		}
	}
	out.Session = p.Session
	out.Session.Epoch = strconv.FormatInt(s.Epoch, 10)
	out.Phase = s.Phase
	out.Checkpoints = heads
	return out, nil
}
func historicalSessionMatches(s State, ref public.MaintenanceSession) bool {
	if s.Plan.Maintenance == nil {
		return false
	}
	initial := s.Plan.Maintenance.Session
	return ref.Target == initial.Target && ref.Plan == initial.Plan && ref.SessionID == initial.SessionID && ref.PrincipalID == initial.PrincipalID
}

// CurrentSession attaches a native handle to the observed durable reference.
// Every subsequent effect or replay still revalidates its phase, epoch and live
// source heads under the owner's writer. Observation alone grants no effect.
func (o *Owner) CurrentSession(ctx context.Context, ref public.MaintenanceSession) (*Session, error) {
	s, e := o.State(ctx)
	if e != nil {
		return nil, e
	}
	if !sessionMatches(s, ref) || ref.Epoch != strconv.FormatInt(s.Epoch, 10) {
		return nil, ErrConflict
	}
	return &Session{o, s.Plan, s.Epoch}, nil
}
