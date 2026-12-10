package sqlite

import (
	"database/sql"
	"errors"
	"testing"
	"wefthq.dev/weft/core/executor"
)

func TestRenewalRealSQLiteBusyRetainsGrant(t *testing.T) {
	leaser, grant, _ := tracedRenewalGrant(t)
	var sequence int
	var name, path string
	if err := leaser.db.QueryRowContext(t.Context(), "PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
		t.Fatal(err)
	}
	if _, err := leaser.db.ExecContext(t.Context(), "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	foreign, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := foreign.Close(); err != nil {
			t.Error(err)
		}
	}()
	tx, err := foreign.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(t.Context(), "UPDATE task_queue SET priority=priority WHERE id=?", grant.Run.Lease.Token); err != nil {
		t.Fatal(err)
	}
	ctx := renewalGrantContext(t.Context(), grant)
	_, err = leaser.RenewLease(ctx, grant.Run.Lease)
	var transient *executor.RenewalTransientError
	if !errors.As(err, &transient) || transient.Category != "store_busy" || errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("real SQLite writer contention became lease loss or unknown error: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	ack, err := leaser.RenewLease(ctx, grant.Run.Lease)
	if err != nil || ack.Lease != grant.Run.Lease {
		t.Fatalf("live fenced grant failed after real BUSY cleared: %+v %v", ack, err)
	}
}
