package escalation

import (
	"path/filepath"
	"testing"
)

func TestOwnerInboxGuardAllowsIndependentSchemaChanges(t *testing.T) {
	s, err := NewStore(filepath.Join(t.TempDir(), "shared.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if _, err = s.db.Exec(`CREATE TABLE independent_fixture(value TEXT);INSERT INTO independent_fixture VALUES('retained');ALTER TABLE independent_fixture RENAME TO renamed_fixture`); err != nil {
		t.Fatal("guard interfered with independent schema", err)
	}
	var value string
	if err = s.db.QueryRow(`SELECT value FROM renamed_fixture`).Scan(&value); err != nil || value != "retained" {
		t.Fatal(value, err)
	}
}
