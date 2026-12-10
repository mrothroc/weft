package poolstore

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/daemon/runstate"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

func projectRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func openTestDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=rw"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func poolTableNames() []string {
	return []string{"_pool_meta", "pool_external_effect_pre_entry_decisions", "pool_fleet_enrollments", "pool_grants",
		"pool_operations", "pool_process_holds", "pool_process_launches",
		"pool_process_recovery_operations", "pool_runs", "pool_workers"}
}

func TestOpenCanonicalCatalog(t *testing.T) {
	for _, existing := range []bool{false, true} {
		name := "fresh"
		if existing {
			name = "shared"
		}
		t.Run(name, func(t *testing.T) {
			root := projectRoot(t)
			path := filepath.Join(root, ".weft", "daemon.db")
			other := filepath.Join(t.TempDir(), "override.db")
			t.Setenv("WEFT_DB", other)
			want := poolTableNames()
			var journalMode string
			if existing {
				if err := runstate.New(path).Initialize(t.Context()); err != nil {
					t.Fatal(err)
				}
				db := openTestDB(t, path)
				if err := db.QueryRow("PRAGMA journal_mode=DELETE").Scan(&journalMode); err != nil || journalMode != "delete" {
					t.Fatalf("set neighbouring journal mode: %q, %v", journalMode, err)
				}
				if _, err := db.Exec("INSERT INTO _run_state_meta(key,value) VALUES ('neighbour','preserve')"); err != nil {
					t.Fatal(err)
				}
				want = append(want, "_run_state_meta", "run_states")
				slices.Sort(want)
			}

			type result struct {
				store *Store
				err   error
			}
			start := make(chan struct{})
			results := make(chan result, 4)
			for range cap(results) {
				go func() {
					<-start
					s, err := Open(t.Context(), root, time.Now)
					results <- result{s, err}
				}()
			}
			close(start)
			for range cap(results) {
				r := <-results
				if r.err != nil {
					t.Errorf("concurrent Open: %v", r.err)
					continue
				}
				if err := r.store.Close(); err != nil {
					t.Error(err)
				}
			}
			if t.Failed() {
				return
			}
			if _, err := os.Stat(other); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("WEFT_DB override was touched: %v", err)
			}
			db := openTestDB(t, path)
			rows, err := db.Query("SELECT name FROM sqlite_schema WHERE type='table' ORDER BY name")
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					_ = rows.Close()
					t.Fatal(err)
				}
				names = append(names, name)
			}
			if err := errors.Join(rows.Err(), rows.Close()); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(names, want) {
				t.Fatalf("table catalog = %v, want %v", names, want)
			}
			var markers int
			if err := db.QueryRow(`SELECT count(*) FROM _pool_meta WHERE
				(key='schema_version' AND value='1') OR
				(key='authority_id' AND length(value)>0) OR
				(key IN ('authority_epoch','cutover_epoch') AND value<>'')`).Scan(&markers); err != nil || markers != 4 {
				t.Fatalf("pool metadata markers = %d, want 4: %v", markers, err)
			}
			wantMode := "wal"
			if existing {
				wantMode = "delete"
				var marker string
				if err := db.QueryRow("SELECT value FROM _run_state_meta WHERE key='neighbour'").Scan(&marker); err != nil || marker != "preserve" {
					t.Fatalf("neighbouring marker = %q: %v", marker, err)
				}
			}
			if err := db.QueryRow("PRAGMA journal_mode").Scan(&journalMode); err != nil || journalMode != wantMode {
				t.Fatalf("journal mode = %q, want %q: %v", journalMode, wantMode, err)
			}
		})
	}
}

func TestSchemaAllowsOneCurrentGrantPerRun(t *testing.T) {
	ctx := t.Context()
	root := projectRoot(t)
	s := openPool(t, root, func() time.Time { return testTime })
	run := enqueueRun(t, s, "schema-grant-run")
	first := acquireGrant(t, s, acquireInput(run.RunID, "one"))
	db := openTestDB(t, filepath.Join(root, ".weft", "daemon.db"))

	// Write directly to exercise the schema constraint independently of Acquire.
	insertNext := func() error {
		_, err := db.ExecContext(ctx, `INSERT INTO pool_grants
			(run_id,attempt,generation,lease_token,worker_id,session_instance,leased_at,expires_at)
			VALUES (?,?,?,?,?,?,?,?)`, first.RunID, first.Attempt+1, first.Generation+1,
			"next-"+first.LeaseToken, first.WorkerID, first.SessionInstance, first.LeasedAt, first.ExpiresAt)
		return err
	}
	err := insertNext()
	if sqliteErr, ok := errors.AsType[*sqlite.Error](err); !ok || sqliteErr.Code() != sqlite3.SQLITE_CONSTRAINT_UNIQUE {
		t.Fatalf("insert second current grant: got %v, want UNIQUE constraint error", err)
	}

	if _, err := db.ExecContext(ctx, `UPDATE pool_grants SET retired_at=?
		WHERE run_id=? AND generation=?`, first.LeasedAt, first.RunID, first.Generation); err != nil {
		t.Fatalf("retire first grant: %v", err)
	}
	if err := insertNext(); err != nil {
		t.Fatalf("insert current grant after retirement: %v", err)
	}
}

func TestOpenRefusesUnknownSchema(t *testing.T) {
	for name, change := range map[string]string{
		"unknown":         "UPDATE _pool_meta SET value='99' WHERE key='schema_version'",
		"partial":         "DROP TABLE pool_workers",
		"partial index":   "DROP INDEX pool_current_grant",
		"missing version": "DELETE FROM _pool_meta WHERE key='schema_version'",
	} {
		t.Run(name, func(t *testing.T) {
			root := projectRoot(t)
			// Seed a complete v1 catalog so each mutation isolates a single defect.
			path := filepath.Join(root, ".weft", "daemon.db")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=rwc"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err := db.Exec(schema + `INSERT INTO _pool_meta VALUES
				('schema_version','1'),('authority_id','fixture'),('authority_epoch','1'),('cutover_epoch','0');`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(change); err != nil {
				t.Fatal(err)
			}
			s, err := Open(t.Context(), root, time.Now)
			if s != nil {
				_ = s.Close()
			}
			if _, ok := errors.AsType[*SchemaError](err); !ok || s != nil {
				t.Fatalf("Open should refuse %s catalog with SchemaError, got %v", name, err)
			}
		})
	}
}

func TestSharedWriterFence(t *testing.T) {
	root := projectRoot(t)
	path := filepath.Join(root, ".weft", "daemon.db")
	s, openErr := Open(t.Context(), root, time.Now)
	if openErr == nil {
		t.Cleanup(func() { _ = s.Close() })
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	// Use the same escalation owner migration fixture as adhoclease's
	// delegatedMaintenanceFence. Begin installs the active owner fence.
	owner, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	mappings := []sqliteguard.Mapping{{SourceIdentity: "source", SourceRoot: root, ProviderNamespace: "owner", RepoRoot: root}}
	digest, err := sqliteguard.MappingDigest(mappings)
	if err != nil {
		t.Fatal(err)
	}
	const session = "pool-fence-session"
	if _, err := owner.MigrationOwner().Begin(t.Context(), sqliteguard.Plan{
		ID: session, SourceFingerprint: strings.Repeat("a", 64), MappingDigest: digest,
		ProviderNamespace: "owner", RepoRoot: root, Mappings: mappings,
	}); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(t.Context(), root, time.Now)
	if reopened != nil {
		_ = reopened.Close()
	}
	assertFenced := func(operation string, err error) {
		t.Helper()
		refusal, ok := errors.AsType[*sqliteguard.MaintenanceError](err)
		if !ok || refusal.SessionID != session || refusal.Reason != "writer_blocked" {
			t.Errorf("%s should refuse active maintenance writer: %v", operation, err)
		}
	}
	assertFenced("Open", err)
	if openErr != nil {
		t.Fatalf("Open before maintenance: %v", openErr)
	}
	assertFenced("existing handle", s.immediate(t.Context(), func(ctx context.Context, conn *sql.Conn) error {
		t.Error("maintenance admitted a pool write")
		_, err := conn.ExecContext(ctx, "INSERT INTO _pool_meta VALUES ('fenced-write','1')")
		return err
	}))
}
