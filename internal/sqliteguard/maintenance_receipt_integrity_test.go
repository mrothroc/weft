package sqliteguard

import "testing"

func TestMaintenanceRetainedReceiptCorrelatesOwnerRow(t *testing.T) {
	for _, arm := range []string{"kind", "target", "payload-digest"} {
		t.Run(arm, func(t *testing.T) {
			owner, plan, begin := maintenanceSessionFixture(t)
			session, err := owner.BeginSession(t.Context(), plan, begin)
			if err != nil {
				t.Fatal(err)
			}
			var query string
			switch arm {
			case "kind":
				query = `UPDATE receipts SET kind='import' WHERE step_id=?`
			case "target":
				query = `UPDATE receipts SET target_id='foreign-plan' WHERE step_id=?`
			case "payload-digest":
				query = `UPDATE receipts SET original=json_set(original,'$.result.receipts[0].payload_digest',?) WHERE step_id=?`
			}
			args := []any{maintenanceStep(begin.OperationID)}
			if arm == "payload-digest" {
				args = []any{begin.Sources[0].LogicalDigest, maintenanceStep(begin.OperationID)}
			}
			if _, err = owner.db.Exec(query, args...); err != nil {
				t.Fatal(err)
			}
			if _, err = session.State(t.Context()); err == nil {
				t.Fatal("corrupted receipt granted session validation", arm)
			}
		})
	}
}
