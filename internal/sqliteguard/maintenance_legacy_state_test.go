package sqliteguard

import "testing"

func TestMaintenanceLegacyStateRequiresEmptyPlan(t *testing.T) {
	for _, original := range []string{`null`, `{"maintenance":null}`, `{"id":""}`} {
		t.Run(original, func(t *testing.T) {
			owner, _, _ := maintenanceSessionFixture(t)
			if _, err := owner.db.Exec(`UPDATE control SET plan=?`, original); err != nil {
				t.Fatal(err)
			}
			if _, err := owner.State(t.Context()); err == nil {
				t.Fatal("malformed legacy evidence was treated as ordinary authority", original)
			}
		})
	}
	owner, _, _ := maintenanceSessionFixture(t)
	if _, err := owner.db.Exec(`UPDATE control SET plan=' { } '`); err != nil {
		t.Fatal(err)
	}
	if _, err := owner.State(t.Context()); err != nil {
		t.Fatal("legitimate empty object refused", err)
	}
}
