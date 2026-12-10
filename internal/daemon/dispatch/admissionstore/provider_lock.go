package admissionstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/pathutil"
)

// WithPreparationLock protects a local preparer until publication or durable
// release. Kernel ownership ends on process exit; it proves no remote drain.
// A successor must still replay the original reservation identity and reconcile.
func (s *Store) WithPreparationLock(ctx context.Context, id string, fn func() error) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if id == "" || fn == nil {
		return ErrConflict
	}
	db, err := s.open(ctx, false)
	if err != nil {
		return err
	}
	c, err := db.Conn(ctx)
	if err != nil {
		return errors.Join(err, db.Close())
	}
	_, err = readPreparation(ctx, c, id)
	err = errors.Join(err, c.Close(), db.Close())
	if err != nil {
		return err
	}
	unlock, err := s.lockRecord(ctx, "dispatch-preparation-", id, false)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	return fn()
}

// LockSchedulerSubmission excludes recovery of a locally running invocation.
// It is acquired before publishing R, and never stands in for provider authority.
func (s *Store) LockSchedulerSubmission(ctx context.Context, id string) (func() error, error) {
	return s.lockRecord(ctx, "dispatch-scheduler-submission-", id, true)
}

func (s *Store) lockRecord(ctx context.Context, prefix, id string, create bool) (func() error, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if id == "" || !filepath.IsAbs(s.path) {
		return nil, ErrConflict
	}
	var f *os.File
	err := s.withFileEffect(ctx, create, func() error {
		root, e := os.OpenRoot(filepath.Dir(s.path))
		if e != nil {
			return e
		}
		defer func() { _ = root.Close() }()
		f, e = pathutil.OpenOrCreateRootFile(root, prefix+digest([]byte(id))+".lock", os.O_RDWR, 0600)
		return e
	})
	if err != nil {
		if f != nil {
			return nil, errors.Join(err, f.Close())
		}
		return nil, err
	}
	held, err := tryEffectLock(f)
	if err != nil {
		return nil, errors.Join(err, f.Close())
	}
	if !held {
		return nil, errors.Join(ErrPreparationBusy, f.Close())
	}
	if err = ctx.Err(); err != nil {
		return nil, errors.Join(err, f.Close())
	}
	return f.Close, nil
}
