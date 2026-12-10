package storeinit

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestLazyHandle_AbsentReadDoesNotOpen(t *testing.T) {
	calls, callbacks := 0, 0
	l := NewLazyHandle(func() (storage.Store, error) { calls++; return &emptyReadStore{}, nil }, func(storage.Store) { callbacks++ })
	root, path := lazyReadProject(t)
	if _, err := l.ResolveRead(context.Background(), path, AbsentReadPolicy{ProjectRoot: root}); err != nil {
		t.Fatal(err)
	}
	if calls != 0 || callbacks != 0 {
		t.Fatalf("absent read opened: calls=%d callbacks=%d", calls, callbacks)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("read materialized store: %v", err)
	}
	if _, err := l.Resolve(); err != nil || calls != 1 || callbacks != 1 {
		t.Fatalf("write failed to resolve: %v calls=%d callbacks=%d", err, calls, callbacks)
	}
}

func TestLazyHandle_ReadSnapshotLifecycle(t *testing.T) {
	root, path := lazyReadProject(t)
	calls := 0
	published := &emptyReadStore{}
	l := NewLazyHandle(func() (storage.Store, error) { calls++; return published, nil }, nil)
	ctx := WithReadSnapshot(context.Background())
	first, err := l.ResolveRead(ctx, path, AbsentReadPolicy{ProjectRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	again, err := l.ResolveRead(ctx, path, AbsentReadPolicy{ProjectRoot: root})
	if err != nil || again != first || calls != 0 {
		t.Fatalf("snapshot changed: %v calls=%d", err, calls)
	}
	next, err := l.ResolveRead(WithReadSnapshot(context.Background()), path, AbsentReadPolicy{ProjectRoot: root})
	if err != nil || next != published || calls != 1 {
		t.Fatalf("next request hid external creation: %v calls=%d", err, calls)
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ResolveRead(ctx, path, AbsentReadPolicy{ProjectRoot: root}); !errors.Is(err, ErrClosed) {
		t.Fatalf("snapshot bypassed close: %v", err)
	}
}

func TestLazyHandle_ReadWithoutHostDecisionUsesSelectedStorePolicy(t *testing.T) {
	root, canonical := lazyReadProject(t)
	for _, tc := range []struct{ name, path string }{
		{"canonical", canonical},
		{"alternate", filepath.Join(root, "uncreated", "store.db")},
		{"alternate-with-missing-project", filepath.Join(root, "uncreated-project", ".weft", "sdlc.db")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected := tc.path
			if err := CheckLegacyStore(t.Context(), selected, root); err != nil {
				t.Errorf("legacy probe failed for absent store %q: %v", selected, err)
			}
			calls, callbacks := 0, 0
			l := NewLazyHandle(func() (storage.Store, error) {
				calls++
				return OpenSQLite(selected, root, false)
			}, func(storage.Store) { callbacks++ })
			t.Cleanup(func() { _ = l.Close() })
			ctx := WithReadSnapshot(t.Context())
			store, err := l.ResolveRead(ctx, selected, AbsentReadPolicy{ProjectRoot: root})
			if selected == canonical {
				if _, empty := store.(*emptyReadStore); err != nil || !empty {
					t.Errorf("canonical absent view = %T, %v", store, err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), selected) || !strings.Contains(err.Error(), canonical) {
					t.Errorf("expected refusal naming %q and %q, got %v", selected, canonical, err)
				}
				if _, err := os.Lstat(filepath.Dir(selected)); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("alternate parent materialized: %v", err)
				}
			}
			if calls != 0 || callbacks != 0 {
				t.Errorf("absent read opened or published: calls=%d callbacks=%d", calls, callbacks)
			}
			if _, err := os.Lstat(selected); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("read materialized %q: %v", selected, err)
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := l.ResolveRead(ctx, selected, AbsentReadPolicy{ProjectRoot: root}); !errors.Is(err, ErrClosed) {
				t.Errorf("read bypassed terminal close: %v", err)
			}
		})
	}
}

func TestLazyHandle_AbsentReadRefuses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "later.db")
	calls, callbacks := 0, 0
	published := &emptyReadStore{}
	l := NewLazyHandle(func() (storage.Store, error) { calls++; return published, nil }, func(storage.Store) { callbacks++ })
	policy := AbsentReadPolicy{RefusalMessage: "selected store is absent; canonical store is elsewhere"}
	first := WithReadSnapshot(context.Background())
	for _, ctx := range []context.Context{first, WithReadSnapshot(context.Background())} {
		_, err := l.ResolveRead(ctx, path, policy)
		var refusal *AbsentReadRefusal
		if !errors.As(err, &refusal) || err.Error() != policy.RefusalMessage || calls != 0 || callbacks != 0 {
			t.Fatalf("read refusal opened or lost message: %v calls=%d callbacks=%d", err, calls, callbacks)
		}
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("refusal created store: %v", err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := l.ResolveRead(first, path, policy); err == nil || calls != 0 {
		t.Fatalf("request snapshot changed: %v calls=%d", err, calls)
	}
	if actual, err := l.ResolveRead(WithReadSnapshot(context.Background()), path, policy); err != nil || actual != published || calls != 1 || callbacks != 1 {
		t.Fatalf("refusal cached across requests: %v calls=%d callbacks=%d", err, calls, callbacks)
	}
}

func TestLazyHandle_WriteAccessBypassesAbsentReadPolicy(t *testing.T) {
	for _, allowEmpty := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused", true: "empty"}[allowEmpty], func(t *testing.T) {
			root, path := lazyReadProject(t)
			calls, callbacks := 0, 0
			published := &emptyReadStore{}
			l := NewLazyHandle(func() (storage.Store, error) {
				calls++
				if calls == 1 {
					return nil, errors.New("retryable")
				}
				if err := os.WriteFile(path, nil, 0600); err != nil {
					return nil, err
				}
				return published, nil
			}, func(storage.Store) { callbacks++ })
			policy := AbsentReadPolicy{ProjectRoot: root}
			if !allowEmpty {
				policy.RefusalMessage = "host refusal"
			}
			ctx := WithReadSnapshot(context.Background())
			_, readErr := l.ResolveRead(ctx, path, policy)
			if (readErr == nil) != allowEmpty || calls != 0 {
				t.Fatalf("read posture: %v calls=%d", readErr, calls)
			}
			writeCtx := WithWriteAccess(ctx)
			if _, err := l.ResolveRead(writeCtx, path, policy); err == nil || err.Error() != "retryable" {
				t.Fatalf("write did not attempt opener: %v", err)
			}
			if actual, err := l.ResolveRead(writeCtx, path, policy); err != nil || actual != published || calls != 2 || callbacks != 1 {
				t.Fatalf("write pre-read did not retry/open: %v calls=%d callbacks=%d", err, calls, callbacks)
			}
			if actual, err := l.ResolveRead(WithReadSnapshot(context.Background()), path, policy); err != nil || actual != published {
				t.Fatalf("next read hid write: %v", err)
			}
			if err := l.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := l.ResolveRead(writeCtx, path, policy); !errors.Is(err, ErrClosed) || calls != 2 {
				t.Fatalf("write bypassed Close: %v calls=%d", err, calls)
			}
		})
	}
}

func lazyReadProject(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	state := filepath.Join(root, ".weft")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(state, "sdlc.db")
}
