package admissionstore

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestAdmissionMigrationExportDistinguishesAbsentAndPartial(t *testing.T) {
	for _, arm := range []string{"absent", "partial", "view"} {
		t.Run(arm, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "daemon.db")
			db, e := sql.Open("sqlite", path)
			if e != nil {
				t.Fatal(e)
			}
			defer func() {
				if e := db.Close(); e != nil {
					t.Error(e)
				}
			}()
			statement := `CREATE TABLE unrelated(id TEXT)`
			if arm == "partial" {
				statement = `CREATE TABLE dispatch_admissions(id TEXT);INSERT INTO dispatch_admissions VALUES('retained')`
			}
			if arm == "view" {
				statement = `CREATE VIEW _dispatch_admission_meta AS SELECT 'x' AS key,'y' AS value`
			}
			if _, e = db.Exec(statement); e != nil {
				t.Fatal(e)
			}
			_, e = New(path).ExportForMaintenance(t.Context())
			expected := ErrConflict
			if arm == "absent" {
				expected = ErrNotFound
			}
			if !errors.Is(e, expected) {
				t.Fatalf("%s owner evidence: got %v, want %v", arm, e, expected)
			}
			if arm == "partial" {
				var id string
				if e = db.QueryRow(`SELECT id FROM dispatch_admissions`).Scan(&id); e != nil || id != "retained" {
					t.Fatal("inventory repaired or lost source data", id, e)
				}
			}
		})
	}
}
