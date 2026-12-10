// Package storeinit owns weft-local's read-write SQLite initialization and lazy lifecycle.
package storeinit

import (
	"context"
	"errors"
	"fmt"
	"os"

	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	pluginmigrations "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite/migrations"
)

// ErrCanonicalStoreAbsent is the no-handle result for a canonical read view.
var ErrCanonicalStoreAbsent = errors.New("canonical project store is absent")

type existingStoreReadKey struct{}

// GuardSelectedStoreOpen applies admission before invoking the caller's opener.
// Opens without mutation authority use SQLite's no-create mode for present
// paths, including if the file disappears between inspection and open.
func GuardSelectedStoreOpen[T any](ctx context.Context, path, root string, open func(string, ...sqlite.OpenOption) (T, error)) (T, error) {
	var zero T
	if path == "" {
		return zero, errors.New("no project store path selected")
	}
	write, _ := ctx.Value(mutationKey{}).(bool)
	read, _ := ctx.Value(existingStoreReadKey{}).(bool)
	if write && !read {
		return open(path)
	}
	selected, err := storepaths.EvaluateRead(path, root, os.Stat)
	var refusal *storepaths.ExpectedStoreRefusal
	if err != nil {
		if read || !errors.As(err, &refusal) || !refusal.CanonicalMatch {
			return zero, err
		}
	}
	if selected.Absent {
		if read {
			return zero, ErrCanonicalStoreAbsent
		}
		if selected.CanonicalAbsent || refusal != nil && refusal.CanonicalMatch {
			return open(selected.Canonical)
		}
		return zero, &storepaths.ExpectedStoreRefusal{Path: selected.Path, Canonical: selected.Canonical}
	}
	result, openErr := open(selected.Path, sqlite.WithExistingFile())
	if openErr != nil {
		return zero, recheckStoreOpenError(selected.Path, root, read, openErr)
	}
	return result, nil
}

func recheckStoreOpenError(path, root string, read bool, openErr error) error {
	fresh, err := storepaths.EvaluateRead(path, root, os.Stat)
	if fresh.Absent && err != nil {
		return err
	}
	if fresh.CanonicalAbsent && read {
		return ErrCanonicalStoreAbsent
	}
	return openErr
}

// OpenSQLite is the single read-write open path for plugin and embedded storage.
// It opens/initializes the SQLite schema, then invokes the plugin-owned task-domain
// cohabitation runner against that freshly opened DB. The runner verifies domain
// invariants and records the plugin ledger steps without touching _weft_meta.
// The verifiers are non-destructive and read-only; the ledger records their work.
//
// Errors are returned so callers fail fast before any task-shaped traffic flows:
// the ledger table could not be created or used, or schema initialization left
// task-domain invariants in a shape the plugin does not recognize. The operator
// needs to see those failures before the store is exposed or advertised as ready.
//
// Failures return a true nil Store: a nil *SQLiteStore assigned to the interface
// would otherwise appear non-nil and must not be mistaken for successful opening.
//
// The read-only opener deliberately bypasses this path: it runs neither schema
// migrations nor plugin cohabitation migrations.
func OpenSQLite(dbPath, projectRoot string, exportEnabled bool, options ...sqlite.OpenOption) (storage.Store, error) {
	return OpenSQLiteContext(context.Background(), dbPath, projectRoot, exportEnabled, options...)
}

// OpenSQLiteContext resolves through the same migration and publication path
// as OpenSQLite with a request-local timer source.
func OpenSQLiteContext(ctx context.Context, dbPath, projectRoot string, exportEnabled bool, options ...sqlite.OpenOption) (storage.Store, error) {
	admission, _ := ctx.Value(projectReadAdmissionKey{}).(*projectReadAdmission)
	var held *storepaths.ProjectStoreGuard
	if admission != nil {
		held = admission.guard
	}
	options = append(options, sqlite.WithProjectStoreAdmission(held, func(guard *storepaths.ProjectStoreGuard) error {
		if held != nil {
			return nil // ResolveRead already checked the legacy sibling.
		}
		return checkLegacyStore(ctx, dbPath, guard)
	}))
	s, err := sqlite.NewWithContext(ctx, dbPath, projectRoot, exportEnabled, options...)
	if err != nil {
		return nil, err
	}
	if held != nil {
		admission.transferred = true
	}
	if s.DecisionMaintenanceHandle() {
		return s, nil
	}
	if err := pluginmigrations.Run(s.DB()); err != nil {
		// The migration failure remains primary; cleanup of the unpublished pool is best effort.
		_ = s.Close()
		return nil, fmt.Errorf("plugin cohabitation migrations: %w", err)
	}
	return s, nil
}
