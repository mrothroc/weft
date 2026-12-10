package embeddedstorage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// SchemaVersionMismatchError reports that an existing SQLite database schema
// version differs from the version expected by this weft-local binary.
type SchemaVersionMismatchError = sqlite.SchemaVersionMismatchError

// OpenAndRegisterSQLiteStorage creates a SQLiteStore and registers all storage
// protocol handlers on the given EmbeddedTransport. This encapsulates the
// SQLite dependency so that callers (e.g., app.go) don't need to import the
// sqlite package directly.
//
// Returns an io.Closer for the caller to close the database when done.
// The returned Closer is the underlying SQLiteStore.
func OpenAndRegisterSQLiteStorage(transport *EmbeddedTransport, dbPath, projectRoot string, exportEnabled bool) (io.Closer, error) {
	store, err := OpenSQLiteStore(dbPath, projectRoot, exportEnabled)
	if err != nil {
		return nil, err
	}
	if err := RegisterBuiltinStorage(transport, store); err != nil {
		// Preserve the registration error while cleaning up the unpublished store.
		_ = store.Close()
		return nil, fmt.Errorf("register storage handlers: %w", err)
	}
	return store, nil
}

// OpenSQLiteStore creates a SQLiteStore and returns it as a storage.Store.
// This encapsulates the SQLite dependency so that CLI commands don't need to
// import the sqlite package directly.
func OpenSQLiteStore(dbPath, projectRoot string, exportEnabled bool) (storage.Store, error) {
	return storeinit.GuardSelectedStoreOpen(context.Background(), dbPath, projectRoot, func(path string, options ...sqlite.OpenOption) (storage.Store, error) {
		return storeinit.OpenSQLite(path, projectRoot, exportEnabled, options...)
	})
}

// OpenSQLiteStoreReadOnly opens an existing SQLiteStore without running schema
// migrations or plugin cohabitation migrations. This is the operator-safe
// dry-run entry path; callers can errors.As(err, *SchemaVersionMismatchError)
// to detect schema drift without mutating the database.
func OpenSQLiteStoreReadOnly(dbPath string) (storage.Store, error) {
	return sqlite.NewReadOnly(dbPath)
}

// LazySQLiteStorage defers SQLite database creation until the first storage
// operation. This allows cloud-only users to install and use weft without
// ever creating a local database file.
type LazySQLiteStorage struct {
	handle *storeinit.LazyHandle
	// Published by the success callback; read only after a successful resolution.
	dispatcher *storageDispatcher
}

// open resolves through storeinit.LazyHandle, which owns opening/migration,
// failure classification and terminal closure. On success the adapter callback
// has prepared the dispatcher and storage:local capability before resolution returns.
func (l *LazySQLiteStorage) open() error {
	_, err := l.handle.Resolve()
	return err
}

// Close delegates terminal shutdown without reading the dispatcher sentinel.
func (l *LazySQLiteStorage) Close() error {
	return l.handle.Close()
}

// SQLiteDB returns the underlying SQLite handle, opening the lazy store on
// demand. It returns an error when the lazy store did not resolve to a SQLite
// backend.
func (l *LazySQLiteStorage) SQLiteDB() (*sql.DB, error) {
	if l == nil {
		return nil, fmt.Errorf("lazy sqlite storage is not configured")
	}
	store, err := l.handle.Resolve()
	if err != nil {
		return nil, err
	}
	dbStore, ok := store.(interface{ DB() *sql.DB })
	if !ok {
		return nil, fmt.Errorf("lazy storage does not expose a SQLite database handle")
	}
	return dbStore.DB(), nil
}

// RegisterLazySQLiteStorage registers storage protocol handlers on the given
// registrar that defer SQLite database creation until the first actual storage
// operation. The returned LazySQLiteStorage implements io.Closer and should be
// stored by the caller for shutdown.
//
// The storage:local capability is registered on capReg only when the database
// is actually opened (on first use), not at registration time.
func RegisterLazySQLiteStorage(reg StorageRegistrar, dbPath, projectRoot string, exportEnabled bool, capReg *capability.Registry) (*LazySQLiteStorage, error) {
	lazy := &LazySQLiteStorage{}
	lazy.handle = storeinit.NewLazyHandleContext(func(ctx context.Context) (storage.Store, error) {
		return storeinit.GuardSelectedStoreOpen(ctx, dbPath, projectRoot, func(path string, options ...sqlite.OpenOption) (storage.Store, error) {
			return storeinit.OpenSQLiteContext(ctx, path, projectRoot, exportEnabled, options...)
		})
	}, func(store storage.Store) {
		// Publish the dispatcher and storage:local only after a successful open+migrate.
		// Build entity handlers through the shared catalog, keeping the dispatcher
		// here rather than re-registering handlers on the external registrar.
		d := newStorageDispatcher()
		registerBuiltinHandlers(d, store)
		lazy.dispatcher = d
		// Registry listeners run synchronously and must not re-enter this handle.
		if capReg != nil {
			capReg.Register(capability.Capability{
				Name: "storage:local", Category: capability.Storage,
				Trust: capability.TrustLocal, Source: "weft-local",
				Label: "Data stored in local SQLite database",
			})
		}
	})

	resolveRead := func(ctx context.Context) (storage.Store, error) {
		return lazy.handle.ResolveRead(ctx, dbPath, storeinit.AbsentReadPolicy{ProjectRoot: projectRoot})
	}
	// Empty reads use a dispatcher for their request-local view. Only a real
	// open publishes the process dispatcher and capability.
	catalog := newStorageDispatcher()
	registerBuiltinHandlers(catalog, nil)
	for _, method := range catalog.methodNames() {
		m := method // capture loop variable
		if err := reg.RegisterHandler("storage", m, func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
			var store storage.Store
			var err error
			if isStorageReadMethod(m) {
				store, err = resolveRead(ctx)
			} else {
				if _, err := catalog.lookup(m, params); err != nil {
					return nil, err
				}
				store, err = lazy.handle.ResolveContext(storeinit.WithStoreMutation(ctx))
			}
			if err != nil {
				if timeout := storeinit.ProjectStoreLockTimeoutProtocolError(err, "FAILED_PRECONDITION"); timeout != nil {
					return nil, timeout
				}
				var refusal *storeinit.AbsentReadRefusal
				if errors.As(err, &refusal) {
					return nil, &ProtocolError{Code: "STORE_READ_REFUSED", Message: refusal.Message}
				}
				return nil, &ProtocolError{
					Code:    "STORAGE_INIT_FAILED",
					Message: fmt.Sprintf("failed to initialize local storage: %v", err),
				}
			}
			if storeinit.IsEmptyReadStore(store) {
				dispatcher := newStorageDispatcher()
				registerBuiltinHandlers(dispatcher, store)
				return dispatcher.handlerFor(m)(ctx, params)
			}
			return lazy.dispatcher.handlerFor(m)(ctx, params)
		}); err != nil {
			return nil, err
		}
	}

	// Readiness uses the same read view and remains independent of any entity.
	if err := reg.RegisterHandler("storage", StorageMethodPing, func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
		if _, err := resolveRead(ctx); err != nil {
			return nil, mapReadinessError(err)
		}
		return marshalEntity(readinessResult{Ready: true})
	}); err != nil {
		return nil, err
	}

	return lazy, nil
}
