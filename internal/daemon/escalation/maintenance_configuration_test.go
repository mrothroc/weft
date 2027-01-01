package escalation

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
	"time"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestM0HistoryOwnerSourceConfiguration(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	owner, err := OpenMigrationOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	config := reflect.ValueOf(owner.Owner).Elem().FieldByName("config")
	if config.FieldByName("SourcePath").String() != path {
		t.Fatal("existing-only owner has no bound SourcePath")
	}
	for _, name := range []string{"CurrentSources", "Operate"} {
		if config.FieldByName(name).IsNil() {
			t.Fatalf("native callback %s missing", name)
		}
	}
}

func TestM0HistorySourceUsesBorrowedTransaction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	identity, err := sqliteguard.FileIdentity(path)
	if err != nil {
		t.Fatal(err)
	}
	plan := sqliteguard.Plan{ID: "plan", ProviderNamespace: "namespace", RepoRoot: filepath.Dir(path), Mappings: []sqliteguard.Mapping{{SourceIdentity: identity, SourceRoot: filepath.Dir(path)}}}
	config := store.m0Config(path)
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
	if _, err = c.ExecContext(t.Context(), `INSERT INTO decision_inbox(id,task_id,question,created_at) VALUES('question','task','choose','2026-11-01T00:00:00.000000000Z')`); err != nil {
		t.Fatal(err)
	}
	after, err := config.CurrentSources(t.Context(), c, plan)
	if err != nil {
		t.Fatal(err)
	}
	if before[0].LogicalDigest == after[0].LogicalDigest {
		t.Fatal("source missed uncommitted owner evidence")
	}
	request := public.MaintenanceRequest{Payload: after[0].InventoryRequest}
	result, err := config.Operate(t.Context(), c, sqliteguard.State{Plan: plan}, public.MethodMaintenanceSourceInventory, request, nil)
	if err != nil || len(result.Sources) != 1 || result.Sources[0].LogicalDigest != after[0].LogicalDigest {
		t.Fatal("closed source query did not use same transaction", result, err)
	}
	request.Payload.Format = "arbitrary-sql"
	if _, err = config.Operate(t.Context(), c, sqliteguard.State{Plan: plan}, public.MethodMaintenanceSourceInventory, request, nil); err == nil {
		t.Fatal("unknown native query accepted")
	}
}

func TestM0HistorySourcePathDoesNotBorrowReservedConnection(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	owner, err := OpenMigrationOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	reservation, err := owner.Reserve(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reservation.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, err = owner.Snapshot(ctx, []string{HistoryTableName}, ""); err != nil {
		t.Fatal("source reader reacquired reserved writer", err)
	}
}

func TestM0OwnerNoOpenTimeRepair(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	store, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.db.Exec(`DROP TABLE decision_inbox`); err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	owner, err := OpenMigrationOwner(path)
	if owner != nil {
		_ = owner.Close()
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
	if err = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='decision_inbox'`).Scan(&count); err != nil || count != 0 {
		t.Fatal("administrative open repaired namespace", count, err)
	}
}
