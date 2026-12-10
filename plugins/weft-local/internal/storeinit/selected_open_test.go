package storeinit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestSelectedStoreOpenDoesNotRecreateDisappearingFile(t *testing.T) {
	root, canonical := lazyReadProject(t)
	selected := filepath.Join(root, "alternate.db")
	fixture, err := OpenSQLite(selected, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), existingStoreReadKey{}, true)
	called := false
	store, err := GuardSelectedStoreOpen(ctx, selected, root, func(path string, options ...sqlite.OpenOption) (storage.Store, error) {
		called = true
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		return OpenSQLiteContext(ctx, path, root, false, options...)
	})
	if store != nil {
		t.Cleanup(func() { _ = store.Close() })
	}
	var refusal *storepaths.ExpectedStoreRefusal
	if !called || store != nil || !errors.As(err, &refusal) || refusal.Path != selected || refusal.Canonical != canonical {
		t.Errorf("disappearing file did not retain selected and canonical refusal paths: %v", err)
	}
	for _, path := range []string{selected, selected + "-wal", selected + "-shm"} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("read recreated %q: %v", path, err)
		}
	}
}

func TestSelectedExistingStoreOpenUsesReadAdmission(t *testing.T) {
	root, selected := lazyReadProject(t)
	state := filepath.Dir(selected)
	fixturePath := filepath.Join(root, "pre-lock.db")
	fixture, err := OpenSQLite(fixturePath, root, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := fixture.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(fixturePath, selected); err != nil {
		t.Fatal(err)
	}

	ctx := t.Context()
	store, err := GuardSelectedStoreOpen(ctx, selected, root, func(path string, options ...sqlite.OpenOption) (storage.Store, error) {
		return OpenSQLiteContext(ctx, path, root, false, options...)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	lock := filepath.Join(state, "project-store.lock")
	assertArchiveAbsent(t, lock)
	guard, err := storepaths.ProbeProjectStore(state, true)
	if !errors.Is(err, storepaths.ErrProjectStoreBusy) {
		_ = guard.Close()
		t.Fatalf("exclusive preview crossed the read admission: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	writer, err := OpenSQLite(selected, root, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = writer.Close() })
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("explicit writer did not materialize the project lock: %v", err)
	}
}
