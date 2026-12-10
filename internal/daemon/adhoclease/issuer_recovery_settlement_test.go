package adhoclease

import (
	"database/sql"
	"testing"
)

func TestBindingSettlementRequiresNoIssuance(t *testing.T) {
	for _, tc := range []struct {
		name, reference, receipt, want string
	}{
		{"unissued", "", "", "never-reserved"},
		{"issued", "binding", "", ""},
		{"receipt", "", "receipt", ""},
		{"foreign reference", "other-binding", "", "never-reserved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := sql.Open("sqlite", ":memory:")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			if _, err := db.Exec(`CREATE TABLE adhoc_task_bindings (binding_id TEXT, lease_token TEXT, plugin_receipt BLOB);
CREATE TABLE adhoc_issued_references (binding_id TEXT);`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO adhoc_task_bindings VALUES ('binding','lease',NULLIF(?,''))`, tc.receipt); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`INSERT INTO adhoc_issued_references SELECT ? WHERE ?<>''`, tc.reference, tc.reference); err != nil {
				t.Fatal(err)
			}
			got, err := bindingSettlement(t.Context(), db, "binding", "lease")
			if err != nil || got != tc.want {
				t.Fatalf("settlement=%q want %q, err=%v", got, tc.want, err)
			}
		})
	}
}
