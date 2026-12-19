package weftlocal

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/enqueue"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func (p *Plugin) registerDaemonHandlers() {
	p.handlers["daemon."+daemonproto.MethodRunContract] = func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		version, err := public.DecodeStageOverrideProbe(raw)
		if err != nil {
			return nil, err
		}
		db, err := p.sqliteDBReadContext(ctx)
		if err != nil {
			return nil, err
		}
		att, err := enqueue.NewSQLiteEnqueuer(db).SubmissionDedupContract(ctx)
		if err != nil {
			return nil, err
		}
		return marshalResult(daemonproto.RunContractResult{StageOverridesVersion: version, Version: daemonproto.RunContractVersion, PoolAdmission: true, RunBinding: true, PoolAdmissionDedup: att.Contract, DedupNamespaceID: att.NamespaceID, ExecutionSettingsVersion: 1, RunStateVersion: 1, PoolArtifactHooksVersion: 1})
	}
	p.handlers["daemon."+daemonproto.MethodEnqueue] = p.handleGuardedDaemonEnqueue
}

func (p *Plugin) sqliteDB() (*sql.DB, error) {
	var open func() (*sql.DB, error)
	if lazy, ok := p.store.(interface{ SQLiteDB() (*sql.DB, error) }); ok {
		open = lazy.SQLiteDB
	}
	return p.resolveSQLiteDB(open)
}

func (p *Plugin) sqliteDBContext(ctx context.Context) (*sql.DB, error) {
	if lazy, ok := p.store.(interface {
		SQLiteDBContext(context.Context) (*sql.DB, error)
	}); ok {
		return p.resolveSQLiteDB(func() (*sql.DB, error) { return lazy.SQLiteDBContext(ctx) })
	}
	return p.sqliteDB()
}

func (p *Plugin) sqliteDBReadContext(ctx context.Context) (*sql.DB, error) {
	if lazy, ok := p.store.(*lazyStore); ok {
		return p.resolveSQLiteDB(func() (*sql.DB, error) {
			view, err := lazy.resolveRead(ctx)
			if err != nil {
				return nil, err
			}
			if storeinit.IsEmptyReadStore(view) {
				return nil, storeinit.ErrCanonicalStoreAbsent
			}
			if dbStore, ok := view.(interface{ DB() *sql.DB }); ok {
				return dbStore.DB(), nil
			}
			return nil, nil
		})
	}
	return p.sqliteDBContext(ctx)
}

func (p *Plugin) resolveSQLiteDB(open func() (*sql.DB, error)) (*sql.DB, error) {
	// Prefer the error-returning accessor when the store exposes one (e.g. the
	// lazy store proxy): it opens the underlying SQLite store on demand and
	// surfaces the open error — including the clear IncompatibleDatabaseError
	// for a foreign/incompatible DB — instead of collapsing it into a generic
	// "no database handle" message.
	if open != nil {
		db, err := open()
		if err != nil {
			return nil, err
		}
		if db == nil {
			return nil, errors.New("local daemon queue unavailable: SQLite store does not expose a database handle")
		}
		return db, nil
	}

	type dbProvider interface {
		DB() *sql.DB
	}

	provider, ok := p.store.(dbProvider)
	if !ok || provider.DB() == nil {
		return nil, errors.New("local daemon queue unavailable: SQLite store does not expose a database handle")
	}
	return provider.DB(), nil
}
