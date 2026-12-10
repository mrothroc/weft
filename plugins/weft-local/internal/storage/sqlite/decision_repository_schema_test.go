package sqlite

import (
	"fmt"
	"strings"
	"testing"
)

func TestDecisionRepositorySchema(t *testing.T) {
	if err := checkDecisionRepositoryTables(newTestStore(t)); err != nil {
		t.Fatal(err)
	}
}

func checkDecisionRepositoryTables(s *SQLiteStore) error {
	for _, name := range []string{"task_decisions", "task_decision_revisions", "decision_run_authorizations", "decision_publication_receipts", "decision_settlement_receipts", "decision_selection_authorizations"} {
		var count int
		if err := s.DB().QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?`, name).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			return fmt.Errorf("native decision repository table missing: %s", name)
		}
	}
	return nil
}

func TestDecisionRepositorySchemaDetectsMissingRunAuthorizations(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.DB().Exec(`DROP TABLE decision_run_authorizations`); err != nil {
		t.Fatal(err)
	}
	if err := checkDecisionRepositoryTables(s); err == nil || !strings.Contains(err.Error(), "decision_run_authorizations") {
		t.Fatal("missing decision_run_authorizations was not detected")
	}
}

func TestDecisionRepositoryMigrationReplayAndRepair(t *testing.T) {
	for _, stamp := range []string{"57", "61", "64", "65"} {
		t.Run(stamp, func(t *testing.T) {
			f := selectionFixture(t)
			first, err := f.l.AuthorizeDecisionSelection(f.ctx, f.s, f.p)
			if err != nil {
				t.Fatal(err)
			}
			var original []byte
			if err = f.s.DB().QueryRow(`SELECT receipt FROM decision_selection_authorizations`).Scan(&original); err != nil {
				t.Fatal(err)
			}
			if _, err = f.s.DB().Exec(`DROP INDEX decision_task_history`); err != nil {
				t.Fatal(err)
			}
			if _, err = f.s.DB().Exec(`UPDATE _weft_meta SET value=? WHERE key='schema_version'`, stamp); err != nil {
				t.Fatal(err)
			}
			path, root := f.s.dbPath, f.s.projectRoot
			if err = f.s.Close(); err != nil {
				t.Fatal(err)
			}
			opened, err := New(path, root, false)
			if err != nil {
				t.Fatal("older stamp replay", err)
			}
			defer func() {
				if err := opened.Close(); err != nil {
					t.Error(err)
				}
			}()
			got, err := opened.ReadDecisionSelection(t.Context(), selectionRead(f.p, first.Receipt), &historyReader{})
			if err != nil || !got.Found || got.Receipts[0].ReceiptID != first.Receipt.ReceiptID {
				t.Fatal("migration lost original authorization", err)
			}
			var after []byte
			if err = opened.DB().QueryRow(`SELECT receipt FROM decision_selection_authorizations`).Scan(&after); err != nil || string(original) != string(after) {
				t.Fatal("migration rewrote receipt bytes", err)
			}
			tx, err := opened.DB().Begin()
			if err != nil {
				t.Fatal(err)
			}
			if err = migrateV65ToV66(tx); err != nil {
				_ = tx.Rollback()
				t.Fatal("repeated migration", err)
			}
			if err = tx.Commit(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDecisionRepositoryMigrationRefusesIncompatibleTable(t *testing.T) {
	s := newTestStore(t)
	if _, err := s.DB().Exec(`ALTER TABLE decision_selection_authorizations ADD COLUMN foreign_field TEXT`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if err = migrateV65ToV66(tx); err == nil {
		t.Fatal("incompatible receipt shape accepted")
	}
}
