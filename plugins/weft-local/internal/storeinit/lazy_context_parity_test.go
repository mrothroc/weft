package storeinit

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestLazyHandleContextParity(t *testing.T) {
	for _, contextual := range []bool{false, true} {
		for _, fatal := range []bool{false, true} {
			ctx := t.Context()
			path := filepath.Join(t.TempDir(), "test.db")
			transient := errors.New("transient test open")
			first := error(transient)
			if fatal {
				first = &sqlite.IncompatibleDatabaseError{Path: path}
			}
			calls, published := 0, 0
			open := func() (storage.Store, error) {
				calls++
				if calls == 1 {
					return nil, first
				}
				return OpenSQLite(path, filepath.Dir(path), false)
			}
			publish := func(storage.Store) { published++ }
			handle := NewLazyHandle(open, publish)
			resolve := handle.Resolve
			if contextual {
				handle = NewLazyHandleContext(func(got context.Context) (storage.Store, error) {
					if got != ctx {
						t.Error("contextual opener did not receive request")
					}
					return open()
				}, publish)
				resolve = func() (storage.Store, error) { return handle.ResolveContext(ctx) }
			}
			if store, err := resolve(); store != nil || err != first {
				t.Fatalf("first resolve = %v, %v", store, err)
			}
			store, err := resolve()
			if fatal {
				if store != nil || err != first || calls != 1 || published != 0 {
					t.Fatalf("fatal latch: store=%v err=%v calls=%d publish=%d", store, err, calls, published)
				}
			} else {
				again, nextErr := resolve()
				if err != nil || store == nil || again != store || nextErr != nil || calls != 2 || published != 1 {
					t.Fatalf("transient retry/cache: err=%v againErr=%v calls=%d publish=%d", err, nextErr, calls, published)
				}
			}
			if err := handle.Close(); err != nil {
				t.Fatal(err)
			}
			if _, err := resolve(); !errors.Is(err, ErrClosed) {
				t.Fatalf("closed handle resolved: %v", err)
			}
		}
	}
}
