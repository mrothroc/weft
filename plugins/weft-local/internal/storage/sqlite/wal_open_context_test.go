package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSQLiteNewWithContextParity(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, contextual := range []bool{false, true} {
		root := t.TempDir()
		path := filepath.Join(root, "store.db")
		open := func() (*SQLiteStore, error) { return New(path, root, false) }
		if contextual {
			open = func() (*SQLiteStore, error) { return NewWithContext(ctx, path, root, false) }
		}
		for i := 0; i < 2; i++ {
			s, err := open()
			if err != nil {
				t.Fatal(err)
			}
			for sql, want := range map[string]string{"PRAGMA busy_timeout": "5000", "PRAGMA foreign_keys": "1", "PRAGMA journal_mode": "wal"} {
				var got string
				if err := s.DB().QueryRow(sql).Scan(&got); err != nil || got != want {
					t.Errorf("%s=%q want %q err=%v", sql, got, want, err)
				}
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestWALOpenIgnoresRequestAuthority(t *testing.T) {
	f := newM0ProviderFixture(t)
	owner, err := OpenM0Provider(t.Context(), f.selected, f.payload)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = owner.Close() })
	req := f.request(t)
	local, err := decodeLocalMaintenancePlan(req.Payload, false)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := providerM0Plan(local, f.selected)
	if err != nil {
		t.Fatal(err)
	}
	activeStore, leaser, grant, _, _, _ := leaseClockFixture(t)
	bound := renewalGrantContext(t.Context(), grant)
	err = owner.WithPreparedObservation(bound, plan, req, func(observation context.Context) error {
		return leaser.WithLeaseMutation(observation, activeStore, false, func(ctx context.Context, _ storage.Store) error {
			assertWALOpenAuthority(t, sqliteguard.OwnerReadContext(ctx), f.store.dbPath)
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func assertWALOpenAuthority(t *testing.T, authority context.Context, sourcePath string) {
	t.Helper()
	if !sqliteguard.PreparedObservationMatches(authority, sourcePath) || authority.Value(leaseTransactionKey{}) == nil {
		t.Fatal("fixture lacks live prepared observation or writer authority")
	}
	guarded, boundary, err := sqliteguard.Open(filepath.Join(t.TempDir(), "guard.db"), "control", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := guarded.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := guarded.Exec(`CREATE TABLE control(singleton INTEGER,phase TEXT,permit_active INTEGER,epoch INTEGER,migration_id TEXT,
		source_fingerprint TEXT,mapping_digest TEXT,provider_namespace TEXT,repo_root TEXT,plan TEXT);
		INSERT INTO control VALUES(1,'retired',0,0,'','','','','','{}');`); err != nil {
		t.Fatal(err)
	}
	boundary.Enable()
	var probe int
	if err := guarded.QueryRowContext(authority, "SELECT 1").Scan(&probe); err != nil || probe != 1 {
		t.Fatalf("polluted request did not exhibit owner-read authority: %v", err)
	}
	type sentinel struct{}
	request, stop := context.WithDeadline(context.WithValue(authority, sentinel{}, "only in caller"), time.Now().Add(time.Hour))
	var arms []execproc.TimeoutArm
	fired := make(chan struct{})
	request = execproc.WithTimeoutSource(request, func(time.Duration) <-chan struct{} {
		t.Error("WAL inherited legacy timer")
		return nil
	}, func(arm execproc.TimeoutArm) <-chan struct{} {
		arms = append(arms, arm)
		return fired
	})
	stop()
	ctx, join := walOpenContext(context.Background(), request, context.WithTimeout)
	defer join()
	if request.Err() == nil || request.Value(sentinel{}) == nil || request.Value(leaseTransactionKey{}) == nil {
		t.Fatal("fixture lacks polluted request")
	}
	if ctx.Err() != nil || ctx.Value(sentinel{}) != nil || ctx.Value(leaseTransactionKey{}) != nil ||
		sqliteguard.PreparedObservationMatches(ctx, sourcePath) ||
		execproc.TimeoutSourceFromContext(ctx) != nil || execproc.TimeoutSourceFromContext(ctx, "unrelated") != nil {
		t.Fatal("WAL inherited caller cancellation, request authority or unrelated timers")
	}
	if dl, ok := ctx.Deadline(); !ok || time.Until(dl) > 5*time.Second {
		t.Fatalf("WAL context has wrong independent deadline: %v (%v)", dl, ok)
	}
	if len(arms) != 1 || arms[0].Owner != "sqlite-wal-open" || arms[0].Duration != 5*time.Second ||
		execproc.TimeoutSourceFromContext(ctx, "sqlite-wal-retry") == nil {
		t.Fatalf("WAL arms: %+v", arms)
	}
	var refused *sqliteguard.MaintenanceError
	if err := guarded.QueryRowContext(ctx, "SELECT 1").Scan(&probe); !errors.As(err, &refused) {
		t.Fatalf("WAL context bypassed native owner read guard: %v", err)
	}
	// An existing-file open inherits the request's cutoff and cancellation,
	// while stripping the same owner and lease values as an ordinary open.
	boundedRequest, cancel := context.WithTimeout(authority, 2*time.Second)
	boundedCtx, stopWAL := walOpenContext(boundedRequest, boundedRequest, context.WithTimeout)
	if deadline, _ := boundedCtx.Deadline(); time.Until(deadline) > 2*time.Second {
		t.Errorf("WAL context exceeded the existing-file deadline: %v", deadline)
	}
	if boundedCtx.Value(leaseTransactionKey{}) != nil || sqliteguard.PreparedObservationMatches(boundedCtx, sourcePath) {
		t.Error("bounded WAL context inherited caller authority")
	}
	defer stopWAL()
	cancel()
	select {
	case <-boundedCtx.Done():
		if !errors.Is(boundedCtx.Err(), context.Canceled) {
			t.Errorf("bounded WAL did not inherit request cancellation: %v", boundedCtx.Err())
		}
	case <-time.After(time.Second):
		t.Error("bounded WAL did not stop after request cancellation")
	}
	close(fired)
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("WAL expiry: %v", ctx.Err())
	}
	root := t.TempDir()
	var route []execproc.TimeoutArm
	open := execproc.WithTimeoutSource(authority, nil, func(arm execproc.TimeoutArm) <-chan struct{} {
		route = append(route, arm)
		return nil
	})
	s, err := NewWithContext(open, filepath.Join(root, "new.db"), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	}()
	var mode string
	if err := s.DB().QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" ||
		len(route) != 1 || route[0].Owner != "sqlite-wal-open" {
		t.Fatalf("authority changed the actual WAL open: mode=%s arms=%+v err=%v", mode, route, err)
	}
}
