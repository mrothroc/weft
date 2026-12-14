package escalation

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

var ErrResolutionConflict = errors.New("escalation already resolved with different attribution")

// AtomicResolver settles a host-owned escalation and its journal evidence on
// one borrowed transaction. Callers validate the physical database before use;
// the acknowledgement owner must also validate the borrowed database itself.
type AtomicResolver interface {
	ResolveEscalationAndAcknowledge(context.Context, string, string, string, func(context.Context, *sql.Tx) error) (*Escalation, error)
	DatabasePath(context.Context) (string, error)
}

func (s *Store) DatabasePath(ctx context.Context) (string, error) {
	ctx, conn, release, err := s.inboxConn(ctx)
	if err != nil {
		return "", err
	}
	defer release()
	rows, err := conn.QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return "", InboxAcquisitionError(ctx, InboxStore, err, false)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var sequence int
		var name, path string
		if err = rows.Scan(&sequence, &name, &path); err != nil {
			return "", InboxAcquisitionError(ctx, InboxStore, err, false)
		}
		if name == "main" {
			return path, nil
		}
	}
	if err = rows.Err(); err != nil {
		return "", InboxAcquisitionError(ctx, InboxStore, err, false)
	}
	return "", ErrNotFound
}

func (s *Store) ResolveEscalationAndAcknowledge(ctx context.Context, id, answer, actor string, ack func(context.Context, *sql.Tx) error) (out *Escalation, err error) {
	if ack == nil {
		return nil, errors.New("atomic escalation acknowledgement is required")
	}
	ctx, conn, release, err := s.inboxConn(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return nil, InboxAcquisitionError(ctx, InboxStore, err, false)
	}
	defer func() {
		rollback := tx.Rollback()
		if rollback != nil && !errors.Is(rollback, sql.ErrTxDone) {
			err = errors.Join(err, rollback)
		}
	}()
	out, err = scanEscalation(tx.QueryRowContext(ctx, `UPDATE decision_inbox SET answer=?,resolved_by=?,resolved_at=? WHERE id=? AND resolved_at IS NULL
 RETURNING id,task_id,question,options_json,metadata_json,created_at,resolved_at,answer,resolved_by,executor_name,context_summary,worktree_path`, answer, actor, timefmt.Format(time.Now()), id))
	if errors.Is(err, ErrNotFound) {
		out, err = scanEscalation(tx.QueryRowContext(ctx, `SELECT id,task_id,question,options_json,metadata_json,created_at,resolved_at,answer,resolved_by,executor_name,context_summary,worktree_path FROM decision_inbox WHERE id=?`, id))
		if err == nil && (out.ResolvedAt == nil || out.Answer != answer || out.ResolvedBy != actor) {
			return nil, ErrResolutionConflict
		}
	}
	if err != nil {
		return nil, InboxAcquisitionError(ctx, InboxStore, err, false)
	}
	if err = ack(ctx, tx); err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (l *LazyStore) DatabasePath(ctx context.Context) (string, error) {
	ctx, cancel := WithInboxBudget(ctx)
	defer cancel()
	s, err := l.ensureStore(ctx)
	if errors.Is(err, errStoreAbsent) {
		err = ErrNotFound
	}
	if err != nil {
		return "", InboxAcquisitionError(ctx, InboxStore, err, false)
	}
	return s.DatabasePath(ctx)
}
func (l *LazyStore) ResolveEscalationAndAcknowledge(ctx context.Context, id, answer, actor string, ack func(context.Context, *sql.Tx) error) (*Escalation, error) {
	ctx, cancel := WithInboxBudget(ctx)
	defer cancel()
	s, err := l.ensureStore(ctx)
	if errors.Is(err, errStoreAbsent) {
		err = ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.ResolveEscalationAndAcknowledge(ctx, id, answer, actor, ack)
}

var _ AtomicResolver = (*Store)(nil)
var _ AtomicResolver = (*LazyStore)(nil)
