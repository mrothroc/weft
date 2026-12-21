package weftlocal

import (
	"context"
	"errors"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// ReadReconcile keeps inspection off the lazy read-write opener, which can
// migrate the store even on first read. Injected stores must support ReadTx too.
func (p *Plugin) ReadReconcile(ctx context.Context, read func(storage.Store) error) (err error) {
	l, ok := p.store.(*lazyStore)
	if !ok {
		return storage.ReadTx(ctx, p.store, read)
	}
	s, err := storeinit.GuardSelectedStoreOpen(ctx, l.dbPath, l.projectRoot, func(path string, _ ...sqlite.OpenOption) (*sqlite.SQLiteStore, error) {
		return sqlite.NewInspectionContext(ctx, path)
	})
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	return storage.ReadTx(ctx, s, read)
}
