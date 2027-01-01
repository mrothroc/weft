//go:build darwin || linux

package cli

import (
	"bytes"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
	"wefthq.dev/weft/internal/testutil/clifixture"
)

// Pool placement runs its own claim at entry, so a design-clearance handoff
// belongs only to ad hoc dispatch. The flags must be refused as invalid input
// before admission, leaving the task's status, claim and history untouched.
func TestDispatchRefusesDesignClearanceForPool(t *testing.T) {
	singleShotCommandFixture(t)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(root, ".weft", "sdlc.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	for _, stmt := range []string{
		`CREATE TABLE tasks (
			id TEXT PRIMARY KEY,
			status TEXT NOT NULL,
			claimed_by TEXT NOT NULL,
			claimed_at TEXT,
			assigned_to TEXT NOT NULL,
			updated_at TEXT NOT NULL
		)`,
		`CREATE TABLE task_status_log (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			from_status TEXT NOT NULL,
			to_status TEXT NOT NULL,
			changed_by TEXT NOT NULL,
			changed_at TEXT NOT NULL,
			reason TEXT NOT NULL
		)`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	const taskID = "pool-clearance-task"
	if _, err := db.Exec(
		`INSERT INTO tasks(id, status, claimed_by, claimed_at, assigned_to, updated_at) VALUES(?, 'in_progress', 'author-A', '2026-12-25T00:00:00.000000Z', 'author-A', '2026-12-25T00:00:00.000000Z')`,
		taskID,
	); err != nil {
		t.Fatal(err)
	}
	type taskRow struct {
		status, claimedBy, claimedAt, assignedTo, updatedAt string
	}
	readTask := func() (taskRow, int) {
		t.Helper()
		var row taskRow
		var claimedAt sql.NullString
		if err := db.QueryRow(`SELECT status, claimed_by, claimed_at, assigned_to, updated_at FROM tasks WHERE id=?`, taskID).Scan(
			&row.status, &row.claimedBy, &claimedAt, &row.assignedTo, &row.updatedAt,
		); err != nil {
			t.Fatal(err)
		}
		row.claimedAt = claimedAt.String
		var history int
		if err := db.QueryRow(`SELECT count(*) FROM task_status_log WHERE task_id=?`, taskID).Scan(&history); err != nil {
			t.Fatal(err)
		}
		return row, history
	}
	before, historyBefore := readTask()

	pool := &clifixture.PoolTripwire{}
	previous := tasksDispatchInvokerFactory
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return pool, nil }
	t.Cleanup(func() { tasksDispatchInvokerFactory = previous })

	cmd := newTasksDispatchCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{
		taskID,
		"--placement", "pool",
		"--design-cleared-by", "X",
		"--design-cleared-reason", "Y",
	})
	err = cmd.Execute()
	if err == nil {
		t.Fatalf("pool dispatch accepted design clearance: %s", out.String())
	}
	var reason interface{ ReasonCode() string }
	if !errors.As(err, &reason) || reason.ReasonCode() != "CLAIM_HANDOFF_INVALID" {
		t.Fatalf("expected CLAIM_HANDOFF_INVALID validation error, got %v", err)
	}
	if !strings.Contains(err.Error(), "--placement adhoc") {
		t.Fatalf("pool refusal does not name --placement adhoc: %v", err)
	}
	if pool.Calls != 0 {
		t.Fatalf("refused design clearance reached the dispatch invoker %d times", pool.Calls)
	}
	after, historyAfter := readTask()
	if after != before || historyAfter != historyBefore {
		t.Fatalf("refused pool clearance changed task: before=%+v history=%d after=%+v history=%d", before, historyBefore, after, historyAfter)
	}
}
