package sqlitetest

import (
	"database/sql"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto/conformancetest"
)

// ObserveAdhoc reads provider-owned facts independently of protocol replies.
func ObserveAdhoc(t *testing.T, db *sql.DB, task string) conformancetest.AdhocObservation {
	t.Helper()
	var o conformancetest.AdhocObservation
	if err := db.QueryRow(`SELECT count(*),COALESCE(sum(outcome='cancelled'),0),COALESCE(sum(outcome='receipt' AND effect_phase<>'refused'),0) FROM adhoc_effect_consumptions`).Scan(&o.Slots, &o.Cancelled, &o.Effects); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM task_progress WHERE task_id=?`, task).Scan(&o.Progress); err != nil {
		t.Fatal(err)
	}
	var keys int
	if err := db.QueryRow(`SELECT count(*) FROM adhoc_issuer_provenance`).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	if o.Slots > 0 && keys != 1 {
		t.Fatal("committed slots lost issuer provenance")
	}
	var guards int
	if err := db.QueryRow(`SELECT count(*) FROM adhoc_task_guards`).Scan(&guards); err != nil {
		t.Fatal(err)
	}
	o.Guard = guards > 0
	return o
}
