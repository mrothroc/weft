// Package runstate owns neutral execution evidence in the source project's
// daemon.db. Records have indefinite retention; this package has no delete or GC.
package runstate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	_ "modernc.org/sqlite"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

var ErrNotFound = executor.ErrRunStateNotFound
var ErrConflict = errors.New("run-state revision or mutation conflict")

type Store struct{ path string }

// New captures a trusted source locator. Cold reads never create the database.
func New(path string) *Store { return &Store{path: path} }
func (s *Store) open(ctx context.Context, create bool) (*sql.DB, error) {
	if !filepath.IsAbs(s.path) {
		return nil, errors.New("run-state locator must be absolute")
	}
	if create {
		if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(s.path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	mode := "rw"
	if create {
		mode = "rwc"
	}
	if err := retryTransient(ctx, func() error { return inboxschema.Probe(ctx, s.path, 0) }); err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", s.connectionURI(mode))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if create {
		bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		err = retryBusy(bounded, func() error {
			if e := inboxschema.CheckCatalog(bounded, db); e != nil {
				return e
			}
			_, e := db.ExecContext(bounded, "PRAGMA journal_mode=WAL")
			return e
		})
		if err != nil {
			return nil, errors.Join(err, db.Close())
		}
	}
	return db, nil
}
func (s *Store) connectionURI(mode string) string {
	return sqliteuri.File(s.path, "mode="+mode)
}

func retryBusy(ctx context.Context, fn func() error) error {
	var last error
	for {
		err := fn()
		if err == nil {
			return nil
		}
		var coded interface{ Code() int }
		if !errors.As(err, &coded) || (coded.Code()&255 != 5 && coded.Code()&255 != 6) {
			if last != nil && ctx.Err() != nil {
				// The bound expired inside the statement: keep the contention that used it up.
				return errors.Join(err, last)
			}
			return err
		}
		last = err
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return errors.Join(ctx.Err(), last)
		case <-timer.C:
		}
	}
}

// retryTransient retries a read or an idempotent setup statement on Go's clock
// within the operation's 5-second bound, the same way BEGIN IMMEDIATE is
// retried. The run-state connection is zero-wait, so a checkpoint, WAL recovery
// or a closing writer can surface a transient SQLITE_BUSY at once. Never use it
// for COMMIT or a statement that may have taken effect outside a transaction.
func retryTransient(ctx context.Context, fn func() error) error {
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return retryBusy(bounded, fn)
}
func immediate(ctx context.Context, db *sql.DB, fn func(*sql.Conn) error) (err error) {
	bounded, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	conn, err := db.Conn(bounded)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if err = retryBusy(bounded, func() error { _, e := conn.ExecContext(bounded, "BEGIN IMMEDIATE"); return e }); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, e := conn.ExecContext(cleanup, "ROLLBACK")
			err = errors.Join(err, e)
		}
	}()
	if err = inboxschema.CheckCatalog(ctx, conn); err != nil {
		return err
	}
	if err = fn(conn); err != nil {
		return err
	}
	if _, err = conn.ExecContext(bounded, "COMMIT"); err != nil {
		return &executor.RunStateRecoveryError{Err: err}
	}
	committed = true
	return nil
}

const runStateColumns = `run_id,schema_version,revision,scope_id,subject_owner,subject_store,COALESCE(task_ref,''),author_ref,workflow_name,workflow_version,workflow_sha256,state_json`

type stateRow interface{ Scan(...any) error }

func scanState(row stateRow) (executor.RunState, error) {
	var state executor.RunState
	var raw []byte
	var version int
	var revision uint64
	var id, scope, owner, store, task, author, name, wversion, digest string
	err := row.Scan(&id, &version, &revision, &scope, &owner, &store, &task, &author, &name, &wversion, &digest, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return state, ErrNotFound
	}
	if err != nil {
		return state, err
	}
	if err = json.Unmarshal(raw, &state); err != nil {
		return state, err
	}
	expected := executor.RunStateContext{ScopeID: scope, Subject: executor.RunStateSubject{Owner: owner, Store: store, TaskRef: task}, AuthorRef: author, Workflow: executor.RunStateWorkflow{Name: name, Version: wversion, SHA256: digest}}
	if version != 1 || state.SchemaVersion != 1 || state.Revision != revision || state.RunID != id || !sameSubject(state.Context, expected) || state.AffinitySessions == nil || state.StageVisits == nil {
		return state, fmt.Errorf("invalid run-state row %q", id)
	}
	return state, nil
}
func load(ctx context.Context, q rowReader, id string) (executor.RunState, error) {
	var state executor.RunState
	err := retryTransient(ctx, func() error {
		var e error
		state, e = scanState(q.QueryRowContext(ctx, "SELECT "+runStateColumns+" FROM run_states WHERE run_id=?", id))
		return e
	})
	return state, err
}

func sameSubject(a, b executor.RunStateContext) bool {
	return a.ScopeID == b.ScopeID && a.Subject == b.Subject && a.AuthorRef == b.AuthorRef && a.Workflow == b.Workflow
}
func (s *Store) read(ctx context.Context, id string) (executor.RunState, error) {
	db, err := s.open(ctx, false)
	if err != nil {
		return executor.RunState{}, err
	}
	defer func() { _ = db.Close() }()
	if err = checkReadSchema(ctx, db); err != nil {
		return executor.RunState{}, err
	}
	return load(ctx, db, id)
}
