package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// The trigger that replaced the store's pooled connection in the
// worker-hardening capstone (trace q43): the worker liveness pulse writes under
// a bounded context, and when that deadline cuts its INSERT while another
// connection holds the writer, the driver reports the connection invalid and
// database/sql replaces it. The replacement must carry the store's pragmas;
// before per-connection pragmas it read busy_timeout=0 and foreign_keys=0 for
// the rest of the process.
func TestPulseDeadlineReplacementKeepsPragmas(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "store.db")
	store, err := New(path, dir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Hold the writer from a second, independent connection.
	holder, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	writer, err := holder.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}

	// The pulse waits on the held writer until its deadline cuts it.
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	err = RecordWorkerPulse(ctx, store.db, WorkerLivenessRecord{ProjectRoot: dir, WorkerID: "worker-1"})
	cancel()
	if err == nil {
		t.Fatal("pulse must fail while another connection holds the writer")
	}
	if !errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		t.Fatalf("pulse must fail at its deadline, got %v", err)
	}

	if _, err := writer.ExecContext(context.Background(), "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	_ = writer.Close()

	for name, want := range map[string]int{"busy_timeout": 5000, "foreign_keys": 1} {
		var got int
		if err := store.db.QueryRow("PRAGMA " + name).Scan(&got); err != nil {
			t.Fatalf("PRAGMA %s: %v", name, err)
		}
		if got != want {
			t.Errorf("after the cut pulse, PRAGMA %s = %d, want %d", name, got, want)
		}
	}
}
