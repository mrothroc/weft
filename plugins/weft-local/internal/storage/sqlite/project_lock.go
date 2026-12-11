package sqlite

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/storepaths"
)

type projectOpenAdmission struct {
	held  *storepaths.ProjectStoreGuard
	check func(*storepaths.ProjectStoreGuard) error
}

// WithProjectStoreAdmission runs the owner check under the opener's shared
// lock. If a read decision already holds the lock, a successful open transfers
// ownership to the SQLite pool. On failure the caller still owns its guard.
func WithProjectStoreAdmission(held *storepaths.ProjectStoreGuard, check func(*storepaths.ProjectStoreGuard) error) OpenOption {
	return func(opts *openOptions) { opts.project = projectOpenAdmission{held: held, check: check} }
}

func lockSQLiteProject(path string, create bool) (*storepaths.ProjectStoreGuard, error) {
	return admitSQLiteProjectOpen(context.Background(), path, create, projectOpenAdmission{})
}

func admitSQLiteProjectOpen(ctx context.Context, path string, create bool, admission projectOpenAdmission) (*storepaths.ProjectStoreGuard, error) {
	dir, err := storepaths.ProjectFamilyDir(path)
	if err != nil {
		return nil, err
	}
	guard := admission.held
	if guard == nil {
		if create {
			guard, err = storepaths.LockProjectStore(dir, true, false)
		} else {
			guard, err = storepaths.ProbeProjectStoreContext(ctx, dir, false)
		}
		if err != nil {
			return nil, err
		}
	} else if guard.Root.Name() != dir {
		return nil, errors.New("project store selection changed before opening")
	}
	if err := checkSQLiteProjectOpen(ctx, path, dir, guard, admission.check); err != nil {
		if admission.held == nil {
			_ = guard.Close()
		}
		return nil, err
	}
	return guard, nil
}

func checkSQLiteProjectOpen(ctx context.Context, path, dir string, guard *storepaths.ProjectStoreGuard, check func(*storepaths.ProjectStoreGuard) error) error {
	if dir != "" && guard == nil {
		// A racing first writer can create the directory after this observation.
		// This read decision will not open it.
		return fmt.Errorf("opening database %q: file does not exist: %w", path, os.ErrNotExist)
	}
	if guard != nil {
		if err := guard.VerifyContext(ctx); err != nil {
			return err
		}
		if err := guard.CheckPending(); err != nil {
			return err
		}
		if err := verifyProjectSQLiteLeaf(guard, path); err != nil {
			return err
		}
	}
	if check != nil {
		return check(guard)
	}
	return nil
}

func verifyProjectSQLiteLeaf(guard *storepaths.ProjectStoreGuard, path string) error {
	base := filepath.Base(path)
	if base != storepaths.ProjectDBFileName && base != storepaths.LegacyProjectDBFileName {
		var err error
		path, err = storepaths.NormalizeStorePath(path)
		if err != nil {
			return err
		}
		base = filepath.Base(path)
	}
	info, err := guard.Root.Lstat(base)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return storepaths.RequireRegularSingleLink(info)
}

func finishSQLiteProjectOpen(guard *storepaths.ProjectStoreGuard, store *SQLiteStore) {
	if store != nil {
		store.projectGuard = guard
	} else {
		_ = guard.Close()
	}
}
