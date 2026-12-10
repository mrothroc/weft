package escalation_test

import (
	"context"
	"database/sql"
	"errors"
	native "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/internal/daemon/escalation"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestOwnerReadCancellationPreservesCause(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	owner, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err = c.ExecContext(t.Context(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.ExecContext(context.Background(), `ROLLBACK`) }()
	if err = escalation.CheckMaintenanceWriter(t.Context(), c); err != nil {
		t.Fatal("valid owner control", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = escalation.CheckMaintenanceWriter(ctx, c)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("owner read cancellation lost its cause: %v", err)
	}
}

type failingOwnerRead struct {
	conn      *sql.Conn
	at, reads int
	row       func() *sql.Row
}

func (q *failingOwnerRead) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	q.reads++
	if q.reads == q.at {
		return q.row()
	}
	return q.conn.QueryRowContext(ctx, query, args...)
}

func ownerReadConnection(t *testing.T, initialized bool) *sql.Conn {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.db")
	if initialized {
		owner, err := escalation.NewStore(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = owner.Close() })
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	c, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	if _, err = c.ExecContext(t.Context(), `BEGIN IMMEDIATE`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = c.ExecContext(context.Background(), `ROLLBACK`) })
	if err = escalation.CheckMaintenanceWriter(t.Context(), c); err != nil {
		t.Fatal("healthy owner", err)
	}
	return c
}

func lockedOwnerRead(t *testing.T, locked bool) func() *sql.Row {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "contention.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if locked {
		if _, err = db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = db.Exec(`CREATE TABLE records(value INTEGER)`); err != nil {
		t.Fatal(err)
	}
	holder, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	begin := "BEGIN EXCLUSIVE"
	if locked {
		begin = "BEGIN"
	}
	if _, err = holder.ExecContext(t.Context(), begin); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = holder.ExecContext(context.Background(), `ROLLBACK`) })
	if locked {
		var count int
		if err = holder.QueryRowContext(t.Context(), `SELECT count(*) FROM records`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return func() *sql.Row { return holder.QueryRowContext(t.Context(), `PRAGMA wal_checkpoint(TRUNCATE)`) }
	}
	return func() *sql.Row { return db.QueryRowContext(t.Context(), `SELECT count(*) FROM records`) }
}

func TestMaintenanceWriterReadErrorsPreserveCause(t *testing.T) {
	for _, boundary := range []struct {
		name        string
		initialized bool
		at          int
	}{{"object", true, 1}, {"version", false, 2}, {"state", true, 2}} {
		for _, failure := range []string{"cancel", "deadline", "busy", "locked"} {
			t.Run(boundary.name+"/"+failure, func(t *testing.T) {
				c := ownerReadConnection(t, boundary.initialized)
				var row func() *sql.Row
				var cause error
				var code int
				switch failure {
				case "cancel", "deadline":
					var ctx context.Context
					var cancel context.CancelFunc
					if failure == "cancel" {
						ctx, cancel = context.WithCancel(t.Context())
						cause = context.Canceled
					} else {
						ctx, cancel = context.WithDeadline(t.Context(), time.Unix(0, 0))
						cause = context.DeadlineExceeded
					}
					cancel()
					row = func() *sql.Row { return c.QueryRowContext(ctx, `SELECT 1`) }
				case "busy", "locked":
					row = lockedOwnerRead(t, failure == "locked")
					code = sqlite3.SQLITE_BUSY
					if failure == "locked" {
						code = sqlite3.SQLITE_LOCKED
					}
				}
				q := &failingOwnerRead{conn: c, at: boundary.at, row: row}
				err := escalation.CheckMaintenanceWriter(t.Context(), q)
				var refusal *sqliteguard.MaintenanceError
				var nativeErr *native.Error
				preserved := errors.Is(err, cause)
				if code != 0 {
					preserved = errors.As(err, &nativeErr) && nativeErr.Code()&0xff == code
				}
				if !preserved || errors.As(err, &refusal) {
					t.Fatalf("owner read %s lost cause: %v", boundary.name, err)
				}
			})
		}
	}
}

func TestMaintenanceWriterGenuineRefusalsPreserved(t *testing.T) {
	for _, tc := range []struct{ name, change, reason string }{
		{"missing-control", `DROP TABLE escalation_owner_control`, "state_unavailable"},
		{"invalid-object", `DROP TABLE escalation_owner_control; CREATE VIEW escalation_owner_control AS SELECT 1`, "state_unavailable"},
		{"missing-row", `DELETE FROM escalation_owner_control`, "state_unavailable"},
		{"invalid-plan", `UPDATE escalation_owner_control SET plan='null'`, "state_unavailable"},
		{"invalid-version", `DROP TABLE escalation_owner_control; UPDATE ` + escalation.MetadataTableName + ` SET value='invalid' WHERE key='schema_version'`, "state_unavailable"},
		{"maintenance", `UPDATE escalation_owner_control SET phase='maintenance'`, "writer_blocked"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := ownerReadConnection(t, true)
			if _, err := c.ExecContext(t.Context(), tc.change); err != nil {
				t.Fatal(err)
			}
			err := escalation.CheckMaintenanceWriter(t.Context(), c)
			var refusal *sqliteguard.MaintenanceError
			if !errors.As(err, &refusal) || refusal.Reason != tc.reason {
				t.Fatalf("genuine owner refusal changed: want=%s error=%v", tc.reason, err)
			}
		})
	}
}
