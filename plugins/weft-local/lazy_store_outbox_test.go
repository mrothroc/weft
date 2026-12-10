package weftlocal

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

func TestLazyStoreOutboxRetriesAndUsesResolvedStore(t *testing.T) {
	root := t.TempDir()
	s, err := sqlite.New(filepath.Join(root, "store.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	transient := errors.New("temporarily locked")
	calls := 0
	l := &lazyStore{dbPath: filepath.Join(root, "store.db"), projectRoot: root, handle: storeinit.NewLazyHandle(func() (storage.Store, error) {
		calls++
		if calls == 1 {
			return nil, transient
		}
		return s, nil
	}, nil)}
	defer func() { _ = l.Close() }()
	if _, err = l.ListPendingEscalations(context.Background(), "", 10); !errors.Is(err, transient) {
		t.Fatalf("first open error=%v", err)
	}
	if _, err = s.DB().Exec(`INSERT INTO pending_escalations VALUES('pause','task',?,1,'{}','2026-10-01T00:00:00.000000000Z',NULL)`, root); err != nil {
		t.Fatal(err)
	}
	rows, err := l.ListPendingEscalations(context.Background(), "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].PauseID != "pause" {
		t.Fatalf("proxy used wrong store: %+v", rows)
	}
	if err = l.DeliverPendingEscalation(context.Background(), "pause", func(storage.PendingEscalation) error { return nil }); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListPendingEscalations(context.Background(), "", 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("consumption not forwarded: %v %v", rows, err)
	}
	if calls != 2 {
		t.Fatalf("open calls=%d, want 2", calls)
	}
}
