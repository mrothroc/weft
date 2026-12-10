package sqlite

import (
	"context"
	"database/sql"
	"reflect"
	"testing"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestM0ProviderOwnerSourceConfiguration(t *testing.T) {
	store := newTestStore(t)
	config := reflect.ValueOf(store.migrationOwner()).Elem().FieldByName("config")
	if config.FieldByName("SourcePath").String() != store.dbPath {
		t.Fatal("provider owner has no bound SourcePath")
	}
	for _, name := range []string{"CurrentSources", "Operate"} {
		if config.FieldByName(name).IsNil() {
			t.Fatalf("provider callback %s missing", name)
		}
	}
}

func TestM0ProviderSourceUsesBorrowedTransaction(t *testing.T) {
	store := newTestStore(t)
	plan := migrationPlan(t, store)
	store.db.SetMaxOpenConns(1)
	config := store.m0Config()
	c, err := store.db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	if _, err = c.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = c.ExecContext(context.WithoutCancel(t.Context()), "ROLLBACK") }()
	before, err := config.CurrentSources(t.Context(), c, plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = c.ExecContext(t.Context(), `INSERT INTO pending_escalations VALUES('pause','task','/repo',1,'{}','2026-11-01T00:00:00.000000000Z',NULL)`); err != nil {
		t.Fatal(err)
	}
	after, err := config.CurrentSources(t.Context(), c, plan)
	if err != nil {
		t.Fatal(err)
	}
	if before[0].LogicalDigest == after[0].LogicalDigest {
		t.Fatal("provider missed uncommitted intent")
	}
	request := public.MaintenanceRequest{Payload: after[0].InventoryRequest}
	result, err := config.Operate(t.Context(), c, sqliteguard.State{Plan: plan}, public.MethodMaintenanceSourceInventory, request, nil)
	if err != nil || len(result.Sources) != 1 || result.Sources[0].LogicalDigest != after[0].LogicalDigest {
		t.Fatal("provider query missed reserved snapshot", result, err)
	}
	request.Payload.Format = "arbitrary-sql"
	if _, err = config.Operate(t.Context(), c, sqliteguard.State{Plan: plan}, public.MethodMaintenanceSourceInventory, request, nil); err == nil {
		t.Fatal("unknown provider query accepted")
	}
}

func TestM0ProviderOwnerNoOpenTimeRepair(t *testing.T) {
	store := newTestStore(t)
	path, root := store.dbPath, store.projectRoot
	if _, err := store.DB().Exec(`DROP TABLE decision_migration_receipts`); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := New(path, root, false, WithDecisionMigrationAccess())
	if opened != nil {
		_ = opened.Close()
	}
	if err == nil {
		t.Fatal("incomplete owner accepted")
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='decision_migration_receipts'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("administrative open repaired receipts", count, err)
	}
}
