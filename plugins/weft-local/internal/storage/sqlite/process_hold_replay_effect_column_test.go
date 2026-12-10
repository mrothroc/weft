package sqlite

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenCurrentStoreRefusesIncompatibleEffectColumns(t *testing.T) {
	for _, tc := range []struct {
		name, change, column string
	}{
		{"provisional_schema", "ALTER TABLE task_queue DROP COLUMN grant_acknowledgement_state", "grant_acknowledgement_state"},
		{"modified_acknowledgement", "ALTER TABLE task_queue DROP COLUMN grant_acknowledgement_state; ALTER TABLE task_queue ADD COLUMN " + grantAcknowledgementColumn + " COLLATE NOCASE", "grant_acknowledgement_state"},
		{"modified_effect_state", "ALTER TABLE task_queue DROP COLUMN external_effect_recovery_state; ALTER TABLE task_queue ADD COLUMN " + externalEffectRecoveryColumn + " COLLATE NOCASE", "external_effect_recovery_state"},
		{"missing_custody", "ALTER TABLE task_queue DROP COLUMN external_effect_recovery_grant", "external_effect_recovery_grant"},
		{"modified_custody", "ALTER TABLE task_queue DROP COLUMN external_effect_recovery_grant; ALTER TABLE task_queue ADD COLUMN external_effect_recovery_grant TEXT COLLATE NOCASE", "external_effect_recovery_grant"},
		{"missing_proof_index", "DROP INDEX idx_effect_pre_entry_root", "idx_effect_pre_entry_root"},
		{"modified_proof_index", "DROP INDEX idx_effect_pre_entry_root; CREATE INDEX idx_effect_pre_entry_root ON external_effect_pre_entry_decisions(project_root,run_id)", "idx_effect_pre_entry_root"},
		{"missing_pre_entry_table", "DROP TABLE IF EXISTS external_effect_pre_entry_decisions", "external_effect_pre_entry_decisions"},
		{"modified_pre_entry_table", "DROP TABLE IF EXISTS external_effect_pre_entry_decisions; CREATE TABLE external_effect_pre_entry_decisions (run_id TEXT)", "external_effect_pre_entry_decisions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "queue.db")
			store, err := New(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.DB().Exec(tc.change); err != nil {
				_ = store.Close()
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := New(path, root, false)
			if err == nil {
				_ = reopened.Close()
				t.Fatal("opener accepted an incompatible queue column")
			}
			if !strings.Contains(err.Error(), tc.column) || !strings.Contains(err.Error(), "recreate the local store") {
				t.Fatalf("opener did not identify the column and explain recovery: %v", err)
			}
		})
	}
}

// A restamped store replays the process-hold successor step. That step accepts
// the external-effect recovery columns only in their exact definitions.
func TestProcessHoldReplayAcceptsOnlyExactEffectColumn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate string
		accept bool
	}{
		{name: "exact", accept: true},
		{name: "variant", mutate: "ALTER TABLE task_queue DROP COLUMN external_effect_recovery_state;ALTER TABLE task_queue ADD COLUMN external_effect_recovery_state TEXT"},
		{name: "missing_acknowledgement", mutate: "ALTER TABLE task_queue DROP COLUMN grant_acknowledgement_state"},
		{name: "variant_acknowledgement", mutate: "ALTER TABLE task_queue DROP COLUMN grant_acknowledgement_state;ALTER TABLE task_queue ADD COLUMN grant_acknowledgement_state TEXT"},
		{name: "missing_custody", mutate: "ALTER TABLE task_queue DROP COLUMN external_effect_recovery_grant"},
		{name: "variant_custody", mutate: "ALTER TABLE task_queue DROP COLUMN external_effect_recovery_grant;ALTER TABLE task_queue ADD COLUMN external_effect_recovery_grant BLOB"},
		{name: "missing_proof_index", mutate: "DROP INDEX idx_effect_pre_entry_root"},
		{name: "modified_proof_index", mutate: "DROP INDEX idx_effect_pre_entry_root; CREATE INDEX idx_effect_pre_entry_root ON external_effect_pre_entry_decisions(project_root,run_id)"},
		{name: "missing_pre_entry_table", mutate: "DROP TABLE IF EXISTS external_effect_pre_entry_decisions"},
		{name: "variant_pre_entry_table", mutate: "DROP TABLE IF EXISTS external_effect_pre_entry_decisions; CREATE TABLE external_effect_pre_entry_decisions (run_id TEXT)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "replay.db")
			s, err := New(path, root, false)
			if err != nil {
				t.Fatal(err)
			}
			if tc.mutate != "" {
				if _, err = s.db.Exec(tc.mutate); err != nil {
					t.Fatal(err)
				}
			}
			if _, err = s.db.Exec("UPDATE _weft_meta SET value='71' WHERE key='schema_version'"); err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
			reopened, err := New(path, root, false)
			if !tc.accept {
				if err == nil {
					_ = reopened.Close()
					t.Fatal("restamped store with an unknown queue shape was accepted")
				}
				return
			}
			if err != nil {
				t.Fatalf("restamped store with the released column was refused: %v", err)
			}
			defer func() { _ = reopened.Close() }()
			var version int
			if err = reopened.DB().QueryRow("SELECT value FROM _weft_meta WHERE key='schema_version'").Scan(&version); err != nil || version != SchemaVersion {
				t.Fatalf("replayed schema version = %d, %v", version, err)
			}
			if err = verifyExternalEffectRecoveryColumn(reopened.DB()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
