//go:build unix

package adhoctest

import (
	"database/sql"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

func assertAdhocGrantReleased(t *testing.T, db *sql.DB, runID string) {
	t.Helper()
	var state string
	if err := db.QueryRow("SELECT state FROM adhoc_grants WHERE run_id=?", runID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if !adhoclease.GrantReleased(state) {
		t.Fatalf("grant retained authority: state=%q", state)
	}
	// Current dispatch retires every outcome through Fence, including success.
	if state != "revoked" {
		t.Fatalf("dispatch did not fence grant: state=%q", state)
	}
}
