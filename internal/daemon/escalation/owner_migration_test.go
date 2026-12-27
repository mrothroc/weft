package escalation

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestEscalationOwnerUpgradePreservesHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	ddl, err := os.ReadFile("testdata/schema_v0.sql")
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	current := strings.NewReplacer("escalations", HistoryTableName, "_escalation_meta", MetadataTableName)
	if _, err = db.Exec(current.Replace(string(ddl))); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO decision_inbox(id,task_id,question,options_json,metadata_json,created_at,resolved_at,answer,resolved_by,executor_name,context_summary,worktree_path) VALUES('pending','task','choose','["yes","no"]','{"source":"original","workspace":"inspection"}','2026-11-01T00:00:00.100000000Z',NULL,'','','fixture','retained context','inspection')`,
		`INSERT INTO decision_inbox(id,task_id,question,options_json,metadata_json,created_at,resolved_at,answer,resolved_by,executor_name,context_summary,worktree_path) VALUES('answered','task','choose again','["yes"]','{"source":"original","workspace":"other"}','2026-11-01T00:00:00.200000000Z','2026-11-01T01:00:00.200000000Z','yes','operator','fixture','other context','other')`,
		`INSERT INTO _decision_inbox_meta(key,value) VALUES('timestamps_normalized','1')`,
	} {
		if _, err = db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := db.Query(`SELECT id,task_id,question,options_json,metadata_json,created_at,resolved_at,answer,resolved_by,executor_name,context_summary,worktree_path FROM decision_inbox ORDER BY created_at,rowid`)
	if err != nil {
		t.Fatal(err)
	}
	var before []*Escalation
	for rows.Next() {
		v, e := scanEscalationRow(rows)
		if e != nil {
			_ = rows.Close()
			t.Fatal(e)
		}
		before = append(before, v)
	}
	if err = rows.Err(); err != nil {
		_ = rows.Close()
		t.Fatal(err)
	}
	if err = rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err = db.Close(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, err := NewStore(path)
		if err != nil {
			t.Fatal(err)
		}
		var version int
		if err = s.db.QueryRow(`SELECT value FROM _decision_inbox_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != 1 {
			_ = s.Close()
			t.Fatal("core owner version not installed", version, err)
		}
		after, err := s.ListAllEscalations(t.Context())
		if err != nil || !reflect.DeepEqual(before, after) {
			t.Fatal("upgrade lost or duplicated history", before, after, err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
func TestEscalationOwnerFutureVersionRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "future.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`INSERT OR REPLACE INTO _decision_inbox_meta(key,value) VALUES('schema_version','99')`); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := openExistingStore(path)
	if opened != nil {
		_ = opened.Close()
	}
	var mismatch interface {
		error
		SchemaVersions() (int, int)
	}
	if !errors.As(err, &mismatch) {
		t.Fatal("future escalation schema accepted", err)
	}
	have, want := mismatch.SchemaVersions()
	if have != 99 || want != 1 {
		t.Fatal(have, want)
	}
}

func TestMaintenanceReadBoundary(t *testing.T) {
	db, b, err := sqliteguard.Open(filepath.Join(t.TempDir(), "owner.db"), "owner_control", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(strings.ReplaceAll(ownerMigrationDDL, "escalation_owner_control", "owner_control") + `INSERT INTO owner_control(singleton,phase,epoch,migration_id,source_fingerprint,mapping_digest,provider_namespace,repo_root,plan) VALUES(1,'legacy',0,'','','','','','{}');CREATE TABLE records(id TEXT);INSERT INTO records VALUES('retained')`); err != nil {
		t.Fatal(err)
	}
	prepared, err := db.Prepare(`SELECT id FROM records`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = prepared.Close() }()
	b.Enable()
	var id string
	if err = prepared.QueryRow().Scan(&id); err != nil || id != "retained" {
		t.Fatal(err)
	}
	if _, err = db.Exec(`UPDATE owner_control SET phase='maintenance'`); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{`SELECT id FROM records`, `WITH value AS (SELECT id FROM records) SELECT id FROM value`, `PRAGMA table_info(records)`} {
		var blocked *sqliteguard.MaintenanceError
		rows, e := db.Query(query)
		if rows != nil {
			_ = rows.Close()
		}
		if !errors.As(e, &blocked) {
			t.Fatal("unfenced read", query, e)
		}
	}
	var blocked *sqliteguard.MaintenanceError
	if err = prepared.QueryRow().Scan(&id); !errors.As(err, &blocked) {
		t.Fatal("prepared statement escaped", err)
	}
	if err = db.QueryRowContext(sqliteguard.OwnerReadContext(t.Context()), `SELECT id FROM records`).Scan(&id); err != nil {
		t.Fatal(err)
	}
}

func TestEscalationOwnerMaintenanceAndRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err = s.InsertEscalation(t.Context(), &Escalation{ID: "retained", TaskID: "task", Question: "Choose?", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	other, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Close() }()
	root := filepath.Dir(path)
	p := sqliteguard.Plan{ID: "migration", SourceFingerprint: strings.Repeat("a", 64), ProviderNamespace: "provider", RepoRoot: root, Mappings: []sqliteguard.Mapping{{SourceIdentity: "source", SourceRoot: root, ProviderNamespace: "provider", RepoRoot: root}}}
	p.MappingDigest, err = sqliteguard.MappingDigest(p.Mappings)
	if err != nil {
		t.Fatal(err)
	}
	session, err := s.MigrationOwner().Begin(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range []func() error{
		func() error { _, e := s.ListAllEscalations(t.Context()); return e },
		func() error { _, e := other.GetEscalation(t.Context(), "retained"); return e },
		func() error { _, e := NewLazyStore(path).CountPendingEscalations(t.Context()); return e },
	} {
		var refusal *sqliteguard.MaintenanceError
		if e := read(); !errors.As(e, &refusal) {
			t.Fatal("maintenance read was not refused", e)
		}
	}
	for _, write := range []func() error{
		func() error { _, e := s.ResolveEscalation(t.Context(), "retained", "answer", "actor"); return e },
		func() error {
			_, e := other.db.Exec(`UPDATE decision_inbox SET answer='forbidden' WHERE id='retained'`)
			return e
		},
	} {
		var refusal *sqliteguard.MaintenanceError
		if e := write(); !errors.As(e, &refusal) {
			t.Fatal("maintenance write was not refused", e)
		}
	}
	if err = session.Advance(t.Context(), "active"); err == nil {
		t.Fatal("metadata session activated store")
	}
	receipt := sqliteguard.Receipt{StepID: "inventory", Kind: "inventory", TargetID: "source", CommandDigest: strings.Repeat("b", 64), Original: json.RawMessage(`{"count":1}`)}
	if err = session.Receipt(t.Context(), receipt); err != nil {
		t.Fatal(err)
	}
	h, err := OpenMigrationOwner(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = h.Close() }()
	resumed, err := h.Begin(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if err = resumed.Receipt(t.Context(), receipt); err != nil {
		t.Fatal(err)
	}
	changed := receipt
	changed.Original = json.RawMessage(`{"count":2}`)
	if err = resumed.Receipt(t.Context(), changed); err == nil {
		t.Fatal("receipt overwritten")
	}
	if err = resumed.Record(t.Context(), sqliteguard.Record{Kind: "escalation", SourceIdentity: "source", SourceID: "retained", DecisionID: "retained", Original: json.RawMessage(`{"question":"mirrored"}`)}); err == nil {
		t.Fatal("core metadata copied editable question")
	}
	var count int
	if err = s.db.QueryRowContext(sqliteguard.OwnerReadContext(t.Context()), `SELECT count(*) FROM escalation_owner_receipts`).Scan(&count); err != nil || count != 1 {
		t.Fatal("receipt replay duplicated", count, err)
	}
	if err = s.db.QueryRowContext(sqliteguard.OwnerReadContext(t.Context()), `SELECT count(*) FROM decision_inbox WHERE id='retained' AND answer=''`).Scan(&count); err != nil || count != 1 {
		t.Fatal("maintenance changed source", count, err)
	}
}

func TestEscalationOwnerSchemaReplayAndRepair(t *testing.T) {
	for _, stamp := range []string{"0", "1"} {
		t.Run(stamp, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "source.db")
			s, err := NewStore(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = s.db.Exec(`DROP TABLE escalation_owner_receipts;DROP TRIGGER escalation_maintenance_UPDATE;UPDATE _decision_inbox_meta SET value=? WHERE key='schema_version'`, stamp); err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = NewStore(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			var count int
			if err = s.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name IN ('escalation_owner_receipts','escalation_maintenance_UPDATE')`).Scan(&count); err != nil || count != 2 {
				t.Fatal(count, err)
			}
		})
	}
}
func TestEscalationOwnerIncompatibleSchemaRollsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source.db")
	s, err := NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db.Exec(`DROP TABLE escalation_owner_receipts;CREATE TABLE escalation_owner_receipts(foreign_shape TEXT);UPDATE _decision_inbox_meta SET value='0' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := NewStore(path)
	if opened != nil {
		_ = opened.Close()
	}
	var incompatible *sqliteguard.SchemaError
	if !errors.As(err, &incompatible) {
		t.Fatal("incompatible owner schema accepted", err)
	}
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var stamp string
	if err = db.QueryRow(`SELECT value FROM _decision_inbox_meta WHERE key='schema_version'`).Scan(&stamp); err != nil || stamp != "0" {
		t.Fatal("failed migration committed", stamp, err)
	}
}
func TestEscalationOwnerMissingMaintenanceSourceDoesNotCreate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "absent.db")
	h, err := OpenMigrationOwner(path)
	if h != nil {
		_ = h.Close()
	}
	if err == nil {
		t.Fatal("missing source accepted")
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("administrative opener created source", err)
	}
}

func TestMaintenanceInitializationSeesConcurrentMarker(t *testing.T) {
	db, b, err := sqliteguard.Open(filepath.Join(t.TempDir(), "owner.db"), "owner_control", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	// The owner commits maintenance after the ordinary opener's preflight,
	// before that opener has observed a legacy row through its read fence.
	if _, err = db.Exec(strings.ReplaceAll(ownerMigrationDDL, "escalation_owner_control", "owner_control") + `INSERT INTO owner_control(singleton,phase,epoch,migration_id,source_fingerprint,mapping_digest,provider_namespace,repo_root,plan) VALUES(1,'maintenance',1,'migration','','','','','{}')`); err != nil {
		t.Fatal(err)
	}
	b.BeginInitialization()
	var refusal *sqliteguard.MaintenanceError
	if _, err = db.Exec(`CREATE TABLE forbidden_repair(id TEXT)`); !errors.As(err, &refusal) {
		t.Fatal("initializer ignored committed maintenance", err)
	}
}

func TestMaintenanceReadUsesMarkerSnapshot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "owner.db")
	db, b, err := sqliteguard.Open(path, "owner_control", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec(`PRAGMA journal_mode=WAL`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(strings.ReplaceAll(ownerMigrationDDL, "escalation_owner_control", "owner_control") + `INSERT INTO owner_control(singleton,phase,epoch,migration_id,source_fingerprint,mapping_digest,provider_namespace,repo_root,plan) VALUES(1,'legacy',0,'','','','','','{}');CREATE TABLE records(value TEXT);INSERT INTO records VALUES('before')`); err != nil {
		t.Fatal(err)
	}
	b.Enable()
	conn, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	rows, err := conn.QueryContext(t.Context(), `SELECT value FROM records WHERE 0`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	writer, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	if _, err = writer.Exec(`BEGIN IMMEDIATE;UPDATE owner_control SET phase='maintenance';UPDATE records SET value='after';COMMIT`); err != nil {
		t.Fatal(err)
	}
	// The ordinary cursor must retain the snapshot on which it admitted reads.
	// The trusted probe observes that same connection without another guard.
	var value string
	if err = conn.QueryRowContext(sqliteguard.OwnerReadContext(t.Context()), `SELECT value FROM records`).Scan(&value); err != nil || value != "before" {
		t.Fatal("read escaped its marker snapshot", value, err)
	}
	if err = rows.Close(); err != nil {
		t.Fatal(err)
	}
	var refusal *sqliteguard.MaintenanceError
	if err = conn.QueryRowContext(t.Context(), `SELECT value FROM records`).Scan(&value); !errors.As(err, &refusal) {
		t.Fatal("next snapshot ignored maintenance", err)
	}
}
