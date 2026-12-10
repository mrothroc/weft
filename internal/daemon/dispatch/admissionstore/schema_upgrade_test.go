package admissionstore

import (
	"database/sql"
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"time"
	"wefthq.dev/weft/core/timefmt"
)

func schemaShape(t *testing.T, path string) []string {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	rows, err := db.Query("SELECT sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			t.Error(err)
		}
	}()
	var shape []string
	for rows.Next() {
		var ddl string
		if err := rows.Scan(&ddl); err != nil {
			t.Fatal(err)
		}
		shape = append(shape, ddl)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return shape
}
func TestProductionOpenerUpgradesV1WithoutChangingAdmissions(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	// The admission table shape is unchanged from v1. Seed its old marker and
	// bytes, then upgrade exclusively through production Resolve.
	if _, err = db.Exec(schema); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec("INSERT INTO _dispatch_admission_meta(key,value) VALUES('schema_version','1'),('authority_id','old-authority')"); err != nil {
		t.Fatal(err)
	}
	scope := scopedAuthority("old-authority", "owner/queue", "enqueue")
	when := timefmt.Format(time.Now().UTC())
	frozen := []byte("{ \"unchanged\": true }")
	if _, err = db.Exec(`INSERT INTO dispatch_admissions(authority_scope,operation_key,operation_kind,input_digest,provider_admission_key,run_id,placement,dispatched_at,frozen_request,session_ref) VALUES(?, 'old-key','enqueue','old-digest','old-provider-key','old-run','pool',?,?,'old-session')`, scope, when, frozen); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	journal := New(path)
	before, err := journal.Lookup(t.Context(), "owner/queue", "enqueue", "old-key", "old-digest")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = journal.Resolve(t.Context(), candidate(), func() string { return "new-run" }); err != nil {
		t.Fatal(err)
	}
	after, err := journal.Lookup(t.Context(), "owner/queue", "enqueue", "old-key", "old-digest")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatal("v1 migration changed admission bytes/identity/session/timestamp")
	}
	db, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	var authority, version string
	if err = db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'").Scan(&authority); err != nil {
		t.Fatal(err)
	}
	if err = db.QueryRow("SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	if authority != "old-authority" || version != "2" {
		t.Fatal("authority/marker changed incorrectly")
	}
	fresh := filepath.Join(t.TempDir(), "daemon.db")
	if _, _, err = New(fresh).Resolve(t.Context(), candidate(), func() string { return "fresh-run" }); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(schemaShape(t, path), schemaShape(t, fresh)) {
		t.Fatal("fresh/upgraded DDL differs")
	}
}
func TestPlacementConflictCannotReusePoolIdentity(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	c := candidate()
	if _, _, err := s.Resolve(t.Context(), c, func() string { return "run" }); err != nil {
		t.Fatal(err)
	}
	c.Placement = "adhoc"
	if _, _, err := s.Resolve(t.Context(), c, func() string { t.Error("placement conflict minted"); return "other" }); !errors.Is(err, ErrConflict) {
		t.Fatal("changed placement reused identity:", err)
	}
}
