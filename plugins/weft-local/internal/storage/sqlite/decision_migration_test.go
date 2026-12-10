package sqlite

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func migrationPlan(t *testing.T, s *SQLiteStore) storage.DecisionMigrationPlan {
	t.Helper()
	ns, err := queueDedupNamespace(t.Context(), s.DB())
	if err != nil {
		t.Fatal(err)
	}
	p := storage.DecisionMigrationPlan{ID: "migration", SourceFingerprint: strings.Repeat("a", 64), ProviderNamespace: ns, RepoRoot: s.projectRoot, Mappings: []storage.DecisionMigrationMapping{{SourceIdentity: "source", SourceRoot: s.projectRoot, ProviderNamespace: ns, RepoRoot: s.projectRoot}}}
	raw, err := json.Marshal(struct {
		Mappings []storage.DecisionMigrationMapping `json:"mappings"`
	}{p.Mappings})
	if err != nil {
		t.Fatal(err)
	}
	p.MappingDigest, err = daemonproto.DispatchRequestDigest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return p
}
func TestDecisionMigrationMaintenanceFencesOpenHandles(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	owner, ok := any(s).(storage.DecisionMigrationOwner)
	if !ok {
		t.Fatal("owner maintenance port missing")
	}
	session, err := owner.BeginDecisionMigration(t.Context(), migrationPlan(t, s))
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range []func() error{
		func() error { _, e := s.GetTask(t.Context(), task.ID); return e },
		func() error {
			var id string
			return s.DB().QueryRow(`SELECT id FROM tasks WHERE id=?`, task.ID).Scan(&id)
		},
	} {
		var blocked *sqliteguard.MaintenanceError
		if e := read(); !errors.As(e, &blocked) {
			t.Fatal("ordinary read was not fenced", e)
		}
	}
	if _, err = s.DB().Exec(`UPDATE tasks SET title='forbidden' WHERE id=?`, task.ID); err == nil {
		t.Fatal("ordinary writer crossed maintenance")
	}
	if _, err = New(s.dbPath, s.projectRoot, false); err == nil {
		t.Fatal("ordinary reopen repaired during maintenance")
	}
	if err = session.Advance(t.Context(), "active"); err == nil {
		t.Fatal("metadata permit activated production")
	}
	if err = session.Receipt(t.Context(), storage.DecisionMigrationReceipt{StepID: "effect", Kind: "resolve", TargetID: task.ID, CommandDigest: strings.Repeat("b", 64), Original: json.RawMessage(`{}`)}); err == nil {
		t.Fatal("metadata permit authorized task recovery")
	}
	if err = session.Receipt(t.Context(), storage.DecisionMigrationReceipt{StepID: "inventory", Kind: "inventory", TargetID: "source", CommandDigest: strings.Repeat("b", 64), Original: json.RawMessage(`{"count":1}`)}); err != nil {
		t.Fatal(err)
	}
}

func TestDecisionMigrationReplayScopeAndRestart(t *testing.T) {
	s := newTestStore(t)
	p := migrationPlan(t, s)
	owner := s.migrationOwner()
	first, err := owner.Begin(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	record := storage.DecisionMigrationRecord{Kind: "intent", SourceIdentity: "source", SourceID: "pause", DecisionID: "mapped-question", Original: json.RawMessage(` {"rich":"preserved"} `)}
	for range 2 {
		if err = first.Record(t.Context(), record); err != nil {
			t.Fatal(err)
		}
	}
	changed := record
	changed.DecisionID = "different-question"
	if err = first.Record(t.Context(), changed); err == nil {
		t.Fatal("intent identity remapped")
	}
	changed = record
	changed.SourceIdentity = "other-source"
	if err = first.Record(t.Context(), changed); err == nil {
		t.Fatal("foreign source admitted")
	}
	altered := p
	altered.SourceFingerprint = strings.Repeat("f", 64)
	if _, err = owner.Begin(t.Context(), altered); err == nil {
		t.Fatal("changed fingerprint resumed")
	}
	if err = first.Advance(t.Context(), "staging"); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := New(s.dbPath, s.projectRoot, false, WithDecisionMigrationAccess())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	again, err := reopened.migrationOwner().Begin(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if err = again.Record(t.Context(), record); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = reopened.DB().QueryRowContext(sqliteguard.OwnerReadContext(t.Context()), `SELECT count(*) FROM decision_migration_records`).Scan(&count); err != nil || count != 1 {
		t.Fatal("replay duplicated provenance", count, err)
	}
	if _, err = reopened.DB().Exec(`UPDATE decision_migration_control SET epoch=epoch+1`); err != nil {
		t.Fatal(err)
	}
	if err = again.Record(t.Context(), record); err == nil {
		t.Fatal("stale epoch replay succeeded")
	}
}

func TestDecisionMigrationSchemaReplayAndRepair(t *testing.T) {
	for _, stamp := range []string{"57", "61", "64", "69", "70", "71"} {
		t.Run(stamp, func(t *testing.T) {
			s := newTestStore(t)
			task := sessionTask(t, s)
			columns := pragmaTableColumns(t, s.DB(), "decision_migration_control")
			if _, err := s.DB().Exec(`DROP TRIGGER decision_maintenance_` + fmt.Sprintf("%x", sha256.Sum256([]byte("tasks"))) + `_update`); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB().Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, stamp); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			fresh, err := New(s.dbPath, s.projectRoot, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = fresh.Close() }()
			if got := pragmaTableColumns(t, fresh.DB(), "decision_migration_control"); !reflect.DeepEqual(columns, got) {
				t.Fatal("replay changed columns", got)
			}
			p := migrationPlan(t, fresh)
			if _, err = fresh.BeginDecisionMigration(t.Context(), p); err != nil {
				t.Fatal(err)
			}
			var blocked *sqliteguard.MaintenanceError
			if _, err = fresh.DB().Exec(`UPDATE tasks SET title='forbidden' WHERE id=?`, task.ID); !errors.As(err, &blocked) {
				t.Fatal("repaired writer fence missing", err)
			}

		})
	}
}

func TestDecisionMigrationIncompleteOwnershipRefused(t *testing.T) {
	for _, damage := range []string{
		`DELETE FROM decision_migration_control`,
		`UPDATE decision_migration_control SET migration_id='unmatched'`,
		`UPDATE decision_migration_control SET phase='active'`,
		`UPDATE decision_migration_control SET permit_active=1,permit_kind='recovery',permit_table='tasks',permit_target='other'`,
	} {
		t.Run(damage, func(t *testing.T) {
			s := newTestStore(t)
			if _, err := s.DB().Exec(damage); err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			opened, err := New(s.dbPath, s.projectRoot, false)
			if opened != nil {
				_ = opened.Close()
			}
			var refusal *sqliteguard.MaintenanceError
			if !errors.As(err, &refusal) {
				t.Fatal("incomplete ownership was repaired or ignored", err)
			}
		})
	}
}

func TestDecisionMigrationReadOnlyRefusedDuringMaintenance(t *testing.T) {
	s := newTestStore(t)
	p := migrationPlan(t, s)
	if _, err := s.BeginDecisionMigration(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	// Checkpoint before opening the explicitly immutable dry-run reader.
	if _, err := s.DB().Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatal(err)
	}
	opened, err := NewReadOnly(s.dbPath)
	if opened != nil {
		_ = opened.Close()
	}
	var refusal *sqliteguard.MaintenanceError
	if !errors.As(err, &refusal) {
		t.Fatal("dry-run ignored maintenance", err)
	}
}

func TestDecisionMigrationIncompatibleSchemaRollsBack(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.DB().Exec(`DROP TABLE decision_migration_receipts;CREATE TABLE decision_migration_receipts(foreign_shape TEXT);UPDATE _weft_meta SET value='70' WHERE key='schema_version'`); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	opened, err := New(s.dbPath, s.projectRoot, false)
	if opened != nil {
		_ = opened.Close()
	}
	if err == nil {
		t.Fatal("incompatible owner schema accepted")
	}
	db, err := sql.Open("sqlite", s.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var version string
	if err = db.QueryRow(`SELECT value FROM _weft_meta WHERE key='schema_version'`).Scan(&version); err != nil || version != "70" {
		t.Fatal("failed migration committed its stamp", version, err)
	}
}

func TestDecisionMigrationMissingMarkerFencesExistingWriter(t *testing.T) {
	s := newTestStore(t)
	task := sessionTask(t, s)
	if _, err := s.DB().Exec(`DELETE FROM decision_migration_control`); err != nil {
		t.Fatal(err)
	}
	var refusal *sqliteguard.MaintenanceError
	if _, err := s.DB().Exec(`UPDATE tasks SET title='forbidden' WHERE id=?`, task.ID); !errors.As(err, &refusal) {
		t.Fatal("missing marker reopened effects", err)
	}
}
