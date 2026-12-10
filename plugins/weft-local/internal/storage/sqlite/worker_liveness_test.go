package sqlite

import (
	"context"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	"wefthq.dev/weft/core/timefmt"
)

// The worker-liveness row is the store-side half of the dispatch-consumer
// liveness signal: the worker daemon upserts one row per project root, and the
// host reads it back to decide whether a redispatched task has anything that
// will actually drain its task_queue entry.
//
// These tests pin the storage contract only (Phase A): an upsert that is
// per-project-not-per-worker, a read of an absent project that is a TYPED
// not-found rather than a zero time that a caller could mistake for "pulse at
// the epoch", and the migration that creates the table on an existing v47 DB.

func TestWorkerLiveness_UpsertThenRead(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	pulse := time.Date(2026, 10, 1, 12, 0, 0, 123456789, time.UTC)
	if err := s.UpsertWorkerLiveness(ctx, WorkerLivenessRecord{
		ProjectRoot: "/repo/alpha",
		WorkerID:    "worker-1",
		LastSeen:    pulse,
	}); err != nil {
		t.Fatalf("UpsertWorkerLiveness: %v", err)
	}

	got, err := s.ReadWorkerLiveness(ctx, "/repo/alpha")
	if err != nil {
		t.Fatalf("ReadWorkerLiveness: %v", err)
	}
	if got.ProjectRoot != "/repo/alpha" {
		t.Errorf("ProjectRoot = %q, want %q", got.ProjectRoot, "/repo/alpha")
	}
	if got.WorkerID != "worker-1" {
		t.Errorf("WorkerID = %q, want %q", got.WorkerID, "worker-1")
	}
	if !got.LastSeen.Equal(pulse) {
		t.Errorf("LastSeen = %v, want %v", got.LastSeen, pulse)
	}

	// The column is lexically comparable, so it MUST carry the canonical
	// fixed-width form: a PRIMARY-KEY row has no rowid tiebreak to rescue a
	// variable-width timestamp.
	var raw string
	if err := s.db.QueryRow(
		`SELECT last_seen FROM worker_liveness WHERE project_root = ?`, "/repo/alpha",
	).Scan(&raw); err != nil {
		t.Fatalf("read raw last_seen: %v", err)
	}
	if want := len(timefmt.Format(pulse)); len(raw) != want {
		t.Errorf("last_seen %q has width %d, want fixed-width %d (use core/timefmt.Format, never RFC3339Nano)", raw, len(raw), want)
	}
}

func TestWorkerLiveness_UpsertIsPerProjectNotPerWorker(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	first := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	second := first.Add(90 * time.Second)

	if err := s.UpsertWorkerLiveness(ctx, WorkerLivenessRecord{
		ProjectRoot: "/repo/alpha", WorkerID: "worker-1", LastSeen: first,
	}); err != nil {
		t.Fatalf("first UpsertWorkerLiveness: %v", err)
	}
	// A DIFFERENT worker taking over the same project must update the single
	// row, not add a second one: otherwise a stopped worker's row goes stale
	// and keeps the project looking alive forever.
	if err := s.UpsertWorkerLiveness(ctx, WorkerLivenessRecord{
		ProjectRoot: "/repo/alpha", WorkerID: "worker-2", LastSeen: second,
	}); err != nil {
		t.Fatalf("second UpsertWorkerLiveness: %v", err)
	}

	var rows int
	if err := s.db.QueryRow(
		`SELECT COUNT(*) FROM worker_liveness WHERE project_root = ?`, "/repo/alpha",
	).Scan(&rows); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if rows != 1 {
		t.Fatalf("worker_liveness rows for /repo/alpha = %d, want 1 (upsert is keyed by project root)", rows)
	}

	got, err := s.ReadWorkerLiveness(ctx, "/repo/alpha")
	if err != nil {
		t.Fatalf("ReadWorkerLiveness: %v", err)
	}
	if got.WorkerID != "worker-2" {
		t.Errorf("WorkerID = %q, want the latest writer %q", got.WorkerID, "worker-2")
	}
	if !got.LastSeen.Equal(second) {
		t.Errorf("LastSeen = %v, want the latest pulse %v", got.LastSeen, second)
	}

	// Projects are independent rows.
	if err := s.UpsertWorkerLiveness(ctx, WorkerLivenessRecord{
		ProjectRoot: "/repo/beta", WorkerID: "worker-3", LastSeen: first,
	}); err != nil {
		t.Fatalf("UpsertWorkerLiveness(/repo/beta): %v", err)
	}
	beta, err := s.ReadWorkerLiveness(ctx, "/repo/beta")
	if err != nil {
		t.Fatalf("ReadWorkerLiveness(/repo/beta): %v", err)
	}
	if beta.WorkerID != "worker-3" {
		t.Errorf("beta WorkerID = %q, want %q", beta.WorkerID, "worker-3")
	}
}

func TestWorkerLiveness_ReadMissingIsTypedNotFound(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	got, err := s.ReadWorkerLiveness(ctx, "/repo/never-pulsed")
	if err == nil {
		t.Fatalf("ReadWorkerLiveness on an unknown project returned a row %#v; want a not-found error", got)
	}
	if !errors.Is(err, ErrWorkerLivenessNotFound) {
		t.Errorf("error = %v, want errors.Is(..., ErrWorkerLivenessNotFound)", err)
	}
	if !got.LastSeen.IsZero() {
		t.Errorf("LastSeen = %v, want the zero time alongside the not-found error", got.LastSeen)
	}
}

// TestWorkerLiveness_UpsertEmptyRootIsValidationNotNotFound pins the sentinel
// boundary: a WRITE with a missing argument is invalid input (a programming
// error), NOT "no pulse recorded". Reusing ErrWorkerLivenessNotFound here would
// let a caller that checks errors.Is(err, ErrWorkerLivenessNotFound) mistake a
// broken write for an absent pulse.
func TestWorkerLiveness_UpsertEmptyRootIsValidationNotNotFound(t *testing.T) {
	s := newTestStore(t)
	err := s.UpsertWorkerLiveness(context.Background(), WorkerLivenessRecord{
		WorkerID: "worker-1",
		LastSeen: time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC),
	})
	if err == nil {
		t.Fatal("UpsertWorkerLiveness with an empty project root returned nil; want a validation error")
	}
	if errors.Is(err, ErrWorkerLivenessNotFound) {
		t.Errorf("error = %v; an empty-root WRITE must not be classified as ErrWorkerLivenessNotFound", err)
	}
}

// TestMigration_V47ToV48_CreatesWorkerLiveness builds a v47 fixture (the table
// dropped back out, schema_version stamped 47) and proves reopening migrates it
// to v48 with a worker_liveness table whose columns match a freshly created
// database — so the frozen migration step and the fresh-schema DDL cannot drift.
func TestMigration_V47ToV48_CreatesWorkerLiveness(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "v47.db")

	store, err := New(dbPath, dir, false)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if _, err := store.db.Exec(`DROP TABLE IF EXISTS worker_liveness`); err != nil {
		t.Fatalf("drop worker_liveness for v47 fixture: %v", err)
	}
	removeAttestationCutoverForHistoricalFixture(t, store.db)
	if _, err := store.db.Exec(
		`UPDATE _weft_meta SET value = ? WHERE key = 'schema_version'`, strconv.Itoa(47),
	); err != nil {
		t.Fatalf("stamp v47: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("close v47 fixture: %v", err)
	}

	migrated, err := New(dbPath, dir, false)
	if err != nil {
		t.Fatalf("New after v47 stamp: %v", err)
	}
	t.Cleanup(func() { _ = migrated.Close() })

	var version string
	if err := migrated.db.QueryRow(
		`SELECT value FROM _weft_meta WHERE key = 'schema_version'`,
	).Scan(&version); err != nil {
		t.Fatalf("read schema version: %v", err)
	}
	if version != strconv.Itoa(SchemaVersion) {
		t.Errorf("schema version after migration = %q, want %d", version, SchemaVersion)
	}

	// The migrated table must be usable, not merely present.
	ctx := context.Background()
	if err := migrated.UpsertWorkerLiveness(ctx, WorkerLivenessRecord{
		ProjectRoot: "/repo/migrated",
		WorkerID:    "worker-1",
		LastSeen:    time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("UpsertWorkerLiveness on migrated DB: %v", err)
	}
	if _, err := migrated.ReadWorkerLiveness(ctx, "/repo/migrated"); err != nil {
		t.Fatalf("ReadWorkerLiveness on migrated DB: %v", err)
	}

	// Column-for-column equality with a fresh v48 database.
	fresh := newTestStore(t)
	migratedCols, err := dbTableColumns(migrated.db, "worker_liveness")
	if err != nil {
		t.Fatalf("columns on migrated DB: %v", err)
	}
	freshCols, err := dbTableColumns(fresh.db, "worker_liveness")
	if err != nil {
		t.Fatalf("columns on fresh DB: %v", err)
	}
	if !reflect.DeepEqual(migratedCols, freshCols) {
		t.Errorf("worker_liveness columns differ:\n migrated=%v\n    fresh=%v", migratedCols, freshCols)
	}
}

// TestMigrationChain_ContinuousToCurrentVersion is the chain contract the
// package did not previously assert: every version from the earliest supported
// one up to SchemaVersion has exactly one forward step, each advancing by one.
// A gap (a bumped SchemaVersion with no step) makes migrateSchema return
// SchemaVersionMismatchError for a database at the version below the gap, which
// no test would otherwise catch.
func TestMigrationChain_ContinuousToCurrentVersion(t *testing.T) {
	if len(migrationSteps) == 0 {
		t.Fatal("migrationSteps is empty")
	}
	first := migrationSteps[0].from

	byFrom := make(map[int]migrationStep, len(migrationSteps))
	for _, step := range migrationSteps {
		if prev, dup := byFrom[step.from]; dup {
			t.Errorf("duplicate migration step from %d: {to:%d} and {to:%d}", step.from, prev.to, step.to)
		}
		byFrom[step.from] = step
	}

	for v := first; v < SchemaVersion; v++ {
		step, ok := byFrom[v]
		if !ok {
			t.Errorf("no migration step from version %d (SchemaVersion is %d): a DB at v%d cannot reach the current schema", v, SchemaVersion, v)
			continue
		}
		if step.to != v+1 {
			t.Errorf("migration step from %d goes to %d, want %d (single-version steps only)", v, step.to, v+1)
		}
	}
	if _, ok := byFrom[SchemaVersion]; ok {
		t.Errorf("migrationSteps has a step FROM the current SchemaVersion %d; the chain must end there", SchemaVersion)
	}
}

// TestWorkerLiveness_DeleteRemovesOnlyMatchingWorker pins the deregistration
// contract: a clean shutdown deletes the row ONLY where the project root AND the
// worker id match. project_root is the PRIMARY KEY, so a delete keyed on the
// root alone would let a stopping worker erase a DIFFERENT worker's fresh pulse
// — turning a live consumer into an absent one and refusing a redispatch that
// could in fact be served.
func TestWorkerLiveness_DeleteRemovesOnlyMatchingWorker(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	now := time.Now().UTC()
	if err := s.UpsertWorkerLiveness(ctx, WorkerLivenessRecord{
		ProjectRoot: "/repo/takeover",
		WorkerID:    "worker-b",
		LastSeen:    now,
	}); err != nil {
		t.Fatalf("UpsertWorkerLiveness: %v", err)
	}

	// worker-a (a predecessor that has already been replaced) deregisters: the
	// row belongs to worker-b now, so it must survive.
	if err := s.DeleteWorkerLiveness(ctx, "/repo/takeover", "worker-a"); err != nil {
		t.Fatalf("DeleteWorkerLiveness (non-matching worker) = %v, want nil", err)
	}
	got, err := s.ReadWorkerLiveness(ctx, "/repo/takeover")
	if err != nil {
		t.Fatalf("ReadWorkerLiveness after a non-matching delete = %v; want worker-b's pulse to survive", err)
	}
	if got.WorkerID != "worker-b" {
		t.Errorf("WorkerID after non-matching delete = %q, want %q", got.WorkerID, "worker-b")
	}

	// The matching worker deregisters: now the row goes.
	if err := s.DeleteWorkerLiveness(ctx, "/repo/takeover", "worker-b"); err != nil {
		t.Fatalf("DeleteWorkerLiveness (matching worker) = %v", err)
	}
	if _, err := s.ReadWorkerLiveness(ctx, "/repo/takeover"); !errors.Is(err, ErrWorkerLivenessNotFound) {
		t.Errorf("ReadWorkerLiveness after the matching delete = %v; want ErrWorkerLivenessNotFound", err)
	}
}

// TestWorkerLiveness_DeleteMissingRowIsNotAnError asserts deregistration is
// idempotent: a worker that never pulsed, or one whose row another worker
// already replaced, must not turn shutdown into an error. Shutdown bookkeeping
// failing would be a worse outcome than a redundant delete.
func TestWorkerLiveness_DeleteMissingRowIsNotAnError(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.DeleteWorkerLiveness(ctx, "/repo/never-pulsed", "worker-1"); err != nil {
		t.Fatalf("DeleteWorkerLiveness on an absent row = %v, want nil (idempotent)", err)
	}
	if _, err := s.ReadWorkerLiveness(ctx, "/repo/never-pulsed"); !errors.Is(err, ErrWorkerLivenessNotFound) {
		t.Errorf("read after deleting an absent row = %v; want ErrWorkerLivenessNotFound", err)
	}

	// Deleting the same row twice is also not an error.
	if err := s.UpsertWorkerLiveness(ctx, WorkerLivenessRecord{ProjectRoot: "/repo/twice", WorkerID: "worker-1", LastSeen: time.Now().UTC()}); err != nil {
		t.Fatalf("UpsertWorkerLiveness: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := s.DeleteWorkerLiveness(ctx, "/repo/twice", "worker-1"); err != nil {
			t.Fatalf("DeleteWorkerLiveness call %d = %v, want nil", i+1, err)
		}
	}
}

// TestWorkerLiveness_DeleteEmptyKeysAreValidation asserts an empty project root
// (or worker id) is a validation error rather than a wildcard delete: an empty
// root would otherwise match nothing usefully, and a caller that passed one has
// a bug worth surfacing.
func TestWorkerLiveness_DeleteEmptyKeysAreValidation(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.DeleteWorkerLiveness(ctx, "", "worker-1"); err == nil {
		t.Error("DeleteWorkerLiveness with an empty project root = nil, want a validation error")
	}
	if err := s.DeleteWorkerLiveness(ctx, "/repo/x", ""); err == nil {
		t.Error("DeleteWorkerLiveness with an empty worker id = nil, want a validation error")
	}
}
