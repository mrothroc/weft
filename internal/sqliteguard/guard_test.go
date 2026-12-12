package sqliteguard

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

func testConnection(t *testing.T) (*sql.DB, *sql.Conn, *connection) {
	t.Helper()
	db, _, err := Open(filepath.Join(t.TempDir(), "owner.db"), "owner_control", nil)
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = db.Close() })
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var wrapped *connection
	if err = conn.Raw(func(raw any) error {
		var ok bool
		wrapped, ok = raw.(*connection)
		if !ok {
			return errors.New("unexpected connection")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return db, conn, wrapped
}

func TestTransactionStatementFraming(t *testing.T) {
	for _, tc := range []struct {
		command          string
		begin, savepoint bool
	}{
		{command: "BEGIN", begin: true},
		{command: "BEGIN;", begin: true},
		{command: " \n/* before */ bEgIn; -- after", begin: true},
		{command: "; /* empty */ BEGIN;", begin: true},
		{command: "COMMIT"}, {command: "COMMIT;"},
		{command: " \t-- before\ncOmMiT/* after */;"},
		{command: "END;"}, {command: "ROLLBACK;"},
		{command: "/* before */ rOlLbAcK; -- after"},
		{command: "ROLLBACK /* comment */ TO SAVEPOINT retained;", savepoint: true},
		{command: "ROLLBACK TRANSACTION /* comment */ TO retained;", savepoint: true},
	} {
		command := tc.command
		t.Run(command, func(t *testing.T) {
			_, conn, c := testConnection(t)
			ending := !tc.begin
			if ending {
				if _, err := conn.ExecContext(t.Context(), "BEGIN"); err != nil {
					t.Fatal(err)
				}
			}
			savepoint := tc.savepoint
			if savepoint {
				if _, err := conn.ExecContext(t.Context(), "SAVEPOINT retained"); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := conn.ExecContext(t.Context(), command); err != nil {
				t.Fatal(err)
			}
			expected := !ending || savepoint
			if c.inTransaction != expected {
				t.Errorf("transaction state after %q = %v, want %v", command, c.inTransaction, expected)
			}
			if expected {
				if _, err := conn.ExecContext(t.Context(), "ROLLBACK"); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

type recordingConnection struct {
	driverConnection
	commands    []string
	commitError error
}

func (r *recordingConnection) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	r.commands = append(r.commands, q)
	if q == "COMMIT" && r.commitError != nil {
		return nil, r.commitError
	}
	return r.driverConnection.ExecContext(ctx, q, args)
}
func TestSchemaTransactionCleanup(t *testing.T) {
	for _, mode := range []string{"committed", "statement failure", "commit failure"} {
		t.Run(mode, func(t *testing.T) {
			_, conn, c := testConnection(t)
			recorder := &recordingConnection{driverConnection: c.raw}
			c.raw = recorder
			statement := "CREATE TABLE retained(id TEXT)"
			expected := []string{"BEGIN IMMEDIATE", statement, "COMMIT"}
			switch mode {
			case "statement failure":
				statement = "CREATE TABLE"
				expected = []string{"BEGIN IMMEDIATE", statement, "ROLLBACK"}
			case "commit failure":
				recorder.commitError = errors.New("commit refused")
				expected = append(expected, "ROLLBACK")
			}
			_, err := conn.ExecContext(t.Context(), statement)
			if (err == nil) != (mode == "committed") {
				t.Fatal("unexpected schema result", err)
			}
			if mode == "commit failure" && !errors.Is(err, recorder.commitError) {
				t.Fatal("original commit failure lost", err)
			}
			if !reflect.DeepEqual(recorder.commands, expected) {
				t.Errorf("schema transaction commands = %q, want %q", recorder.commands, expected)
			}
			var count int
			if err = conn.QueryRowContext(t.Context(), `SELECT count(*) FROM sqlite_master WHERE name='retained'`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if (count == 1) != (mode == "committed") {
				t.Fatal("schema transaction did not commit/rollback correctly", count)
			}
		})
	}
}

func TestRecycledConnectionResetsTransactionState(t *testing.T) {
	db, conn, c := testConnection(t)
	if _, err := conn.ExecContext(t.Context(), "BEGIN"); err != nil {
		t.Fatal(err)
	}
	// Model the backend completing a transaction independently of the cached
	// state. Returning this connection must not carry that state to its borrower.
	if err := conn.Raw(func(any) error { _, err := c.raw.ExecContext(t.Context(), "COMMIT", nil); return err }); err != nil {
		t.Fatal(err)
	}
	if !c.inTransaction {
		t.Fatal("fixture did not retain stale bookkeeping")
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	recycled, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = recycled.Close() }()
	if err = recycled.Raw(func(raw any) error {
		if raw != c {
			t.Error("test did not recycle the same physical connection")
		}
		if c.inTransaction {
			t.Error("recycled connection retained transaction state")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	recorder := &recordingConnection{driverConnection: c.raw}
	c.raw = recorder
	if _, err = recycled.ExecContext(t.Context(), "CREATE TABLE next_borrower(id TEXT)"); err != nil {
		t.Fatal(err)
	}
	if len(recorder.commands) == 0 || recorder.commands[0] != "BEGIN IMMEDIATE" {
		t.Error("recycled schema writer omitted its own reservation", recorder.commands)
	}
}

// Model modernc's ExecContext when cancellation wins its interrupt flag
// just before SQLite steps BEGIN. The step can succeed while the driver
// returns ctx.Err() and still considers the connection reusable.
type cancelReadBegin struct {
	driverConnection
	cancel context.CancelFunc
}

func (c *cancelReadBegin) ExecContext(ctx context.Context, q string, args []driver.NamedValue) (driver.Result, error) {
	if q == "BEGIN" && c.cancel != nil {
		c.cancel()
		c.cancel = nil
		result, err := c.driverConnection.ExecContext(context.WithoutCancel(ctx), q, args)
		if err != nil {
			return nil, err
		}
		return result, ctx.Err()
	}
	return c.driverConnection.ExecContext(ctx, q, args)
}

func TestCanceledReadBeginDoesNotPoisonNextBorrower(t *testing.T) {
	db, conn, c := testConnection(t)
	c.b.BeginInitialization()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.raw = &cancelReadBegin{driverConnection: c.raw, cancel: cancel}
	var n int
	if err := conn.QueryRowContext(ctx, "SELECT 1").Scan(&n); !errors.Is(err, context.Canceled) {
		t.Fatalf("interrupted read = %v, want cancellation", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(t.Context(), "SELECT 2").Scan(&n); err != nil || n != 2 {
		t.Fatalf("next guarded read = %d, %v", n, err)
	}
}
