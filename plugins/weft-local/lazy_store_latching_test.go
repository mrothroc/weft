package weftlocal

import (
	"errors"
	"fmt"
	"path/filepath"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
)

// fakeOpenedStore satisfies storage.Store via embedding purely so resolve() can
// return a non-nil interface value. Only Close() is ever called through the
// proxy; every other method is promoted from the embedded (nil) interface and
// would panic if invoked, which pins that these tests do not accidentally call
// into the store.
type fakeOpenedStore struct {
	storage.Store
	closed atomic.Int32
}

func (f *fakeOpenedStore) Close() error {
	f.closed.Add(1)
	return nil
}

// TestLazyStore_LatchesTransientErrorRetries pins AJ finding 6 at the plugin
// lazy store: a TRANSIENT open failure (e.g. SQLITE_BUSY "database is locked",
// an I/O error) must NOT be latched for the process lifetime. The next resolve
// must re-attempt the open and succeed.
//
// This is the red test for the old sync.Once shape: sync.Once records the
// ATTEMPT, not the outcome, so the first failure spent the Once and the second
// call returned the stale transient error forever.
func TestLazyStore_LatchesTransientErrorRetries(t *testing.T) {
	l := newLazyStore(filepath.Join(t.TempDir(), "unused.db"), t.TempDir(), false)
	var calls atomic.Int32
	l.handle = storeinit.NewLazyHandle(func() (storage.Store, error) {
		if calls.Add(1) == 1 {
			return nil, errors.New("database is locked")
		}
		return &fakeOpenedStore{}, nil
	}, nil)

	if _, err := l.resolve(); err == nil {
		t.Fatal("first resolve returned no error; want the injected transient failure")
	}
	if calls.Load() != 1 {
		t.Fatalf("open calls after first resolve = %d, want 1", calls.Load())
	}

	// The transient failure must not be latched: the next call retries and
	// succeeds.
	s, err := l.resolve()
	if err != nil {
		t.Fatalf("second resolve returned a latched transient error: %v", err)
	}
	if s == nil {
		t.Fatal("second resolve returned a nil store after a successful open")
	}
	if calls.Load() != 2 {
		t.Fatalf("open calls after second resolve = %d, want 2 (transient must retry)", calls.Load())
	}
	if again, err := l.resolve(); err != nil || again != s || calls.Load() != 2 {
		t.Fatalf("recovered store not reused: %v, calls %d", err, calls.Load())
	}

}

// TestLazyStore_LatchesFatalIncompatibleError pins the OTHER half: a genuine
// incompatible-schema error is FATAL. Re-opening a foreign or newer-schema DB
// cannot succeed, so the error is latched — every later call reports it as the
// same typed error, and the opener runs exactly ONCE. Both classes mapError
// surfaces as INCOMPATIBLE_DATABASE are covered, bare and wrapped.
func TestLazyStore_LatchesFatalIncompatibleError(t *testing.T) {
	foreign := &sqlite.IncompatibleDatabaseError{Path: "weft.db", Detail: "missing from_status"}
	newer := &sqlite.SchemaVersionMismatchError{Have: sqlite.SchemaVersion + 1, Want: sqlite.SchemaVersion}
	cases := []struct {
		name  string
		err   error
		match func(error) bool
	}{
		{"foreign lineage", foreign, func(err error) bool {
			var target *sqlite.IncompatibleDatabaseError
			return errors.As(err, &target)
		}},
		{"foreign lineage wrapped", fmt.Errorf("initializing schema: %w", foreign), func(err error) bool {
			var target *sqlite.IncompatibleDatabaseError
			return errors.As(err, &target)
		}},
		{"newer schema", newer, func(err error) bool {
			var target *sqlite.SchemaVersionMismatchError
			return errors.As(err, &target)
		}},
		{"newer schema wrapped", fmt.Errorf("initializing schema: %w", newer), func(err error) bool {
			var target *sqlite.SchemaVersionMismatchError
			return errors.As(err, &target)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := newLazyStore(filepath.Join(t.TempDir(), "unused.db"), t.TempDir(), false)
			var calls atomic.Int32
			l.handle = storeinit.NewLazyHandle(func() (storage.Store, error) {
				calls.Add(1)
				return nil, tc.err
			}, nil)

			for i := 0; i < 3; i++ {
				_, err := l.resolve()
				if err == nil {
					t.Fatalf("resolve call %d returned no error; want the fatal incompatible-schema error", i+1)
				}
				if !tc.match(err) {
					t.Fatalf("resolve call %d error lost its type: %v", i+1, err)
				}
			}
			if calls.Load() != 1 {
				t.Fatalf("open calls = %d, want 1 (a fatal error must be latched, not re-attempted)", calls.Load())
			}
		})
	}
}

// TestLazyStore_ClosedBeforeOpenIsTerminal pins that the Close race semantics
// are unchanged by the retry rule: a proxy closed BEFORE its first open is
// TERMINAL — resolve returns errStoreClosed and the opener never runs, rather
// than the retry rule re-opening a store nobody will close.
func TestLazyStore_ClosedBeforeOpenIsTerminal(t *testing.T) {
	l := newLazyStore(filepath.Join(t.TempDir(), "unused.db"), t.TempDir(), false)
	var calls atomic.Int32
	l.handle = storeinit.NewLazyHandle(func() (storage.Store, error) {
		calls.Add(1)
		return &fakeOpenedStore{}, nil
	}, nil)

	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := l.resolve(); !errors.Is(err, errStoreClosed) {
		t.Fatalf("resolve after Close = %v, want errStoreClosed", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("open ran %d time(s) after Close; a terminal Close must not open", calls.Load())
	}
}
