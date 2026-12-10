package admissionstore

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"modernc.org/sqlite"
)

type preparationSchemaBarrier struct {
	ctx              context.Context
	entered, release chan struct{}
	once             sync.Once
}

var preparationSchemaBarriers sync.Map

func init() {
	// Registration happens before connections exist. Only this test's trigger
	// invokes the function; a per-fixture token keeps concurrent fixtures apart.
	sqlite.MustRegisterScalarFunction("weft_test_redundant_init_barrier", 1, func(_ *sqlite.FunctionContext, args []driver.Value) (driver.Value, error) {
		value, ok := preparationSchemaBarriers.Load(args[0])
		if !ok {
			return nil, errors.New("unknown preparation schema barrier")
		}
		barrier := value.(*preparationSchemaBarrier)
		barrier.once.Do(func() { close(barrier.entered) })
		select {
		case <-barrier.release:
			return nil, nil
		case <-barrier.ctx.Done():
			return nil, barrier.ctx.Err()
		}
	})
}

// A fully initialized journal must not repeat its schema bootstrap on each hot
// preparation. Park the redundant schema-version INSERT, not a real task write,
// and prove that it unnecessarily owns SQLite's single writer meanwhile.
func TestWarmPreparationDoesNotReenterSchemaWriter(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	if err := s.Initialize(t.Context()); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", s.path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second) // watchdog only
	defer cancel()
	barrier := &preparationSchemaBarrier{ctx: ctx, entered: make(chan struct{}), release: make(chan struct{})}
	token := s.path
	preparationSchemaBarriers.Store(token, barrier)
	defer preparationSchemaBarriers.Delete(token)
	// The token is a value in a table, rather than interpolated SQL. The trigger
	// observes only the already-present schema_version key's attempted insertion.
	if _, err = db.ExecContext(ctx, "CREATE TABLE busy_test_probe(token TEXT NOT NULL)"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, "INSERT INTO busy_test_probe VALUES(?)", token); err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `CREATE TRIGGER park_redundant_schema BEFORE INSERT ON _dispatch_admission_meta
 WHEN NEW.key='schema_version' BEGIN
 SELECT weft_test_redundant_init_barrier(token) FROM busy_test_probe;
 END`); err != nil {
		t.Fatal(err)
	}
	observer, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := observer.Close(); err != nil {
			t.Error(err)
		}
	}()
	// This independent diagnostic contender probes ownership immediately. It
	// does not change the production connection's unchanged 5000 ms handler.
	if _, err = observer.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	raw := prepRequest(t, "warm-preparation")
	otherRaw := prepRequest(t, "independent-preparation")
	done := make(chan error, 1)
	go func() {
		done <- s.PrepareSession(ctx, "owner/queue", "enqueue", "warm-key", digest([]byte("input")), raw, time.Now())
	}()
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(barrier.release) }) }
	defer unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
		return
	case <-barrier.entered:
		started := time.Now()
		_, err := observer.ExecContext(ctx, "BEGIN IMMEDIATE")
		var sqliteErr *sqlite.Error
		if !errors.As(err, &sqliteErr) || sqliteErr.Code()&0xff != 5 {
			t.Errorf("diagnostic contender did not observe SQLite writer ownership: %v", err)
			if err == nil {
				_, _ = observer.ExecContext(ctx, "ROLLBACK")
			}
		}
		t.Logf("redundant schema INSERT parked; independent writer probe returned %v in %s", err, time.Since(started))
		started = time.Now()
		err = New(s.path).PrepareSession(ctx, "owner/queue", "enqueue", "independent-key", digest([]byte("independent-input")), otherRaw, time.Now())
		if !errors.As(err, &sqliteErr) || sqliteErr.Code()&0xff != 5 {
			t.Errorf("independent preparation did not reach the held writer's busy refusal: %v", err)
		}
		t.Logf("real PrepareSession while redundant schema work remained parked: %v after %s", err, time.Since(started))
		t.Error("warm preparation repeated schema bootstrap while holding the SQLite writer")
	case <-ctx.Done():
		t.Fatal("preparation reached neither completion nor schema barrier:", ctx.Err())
	}
	// Release and join explicitly even on the red assertion. No sleep, load or
	// retry loop determines the result.
	unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("preparation after barrier release: %v", err)
		}
	case <-ctx.Done():
		t.Error("preparation did not finish after schema barrier release:", ctx.Err())
	}
}
