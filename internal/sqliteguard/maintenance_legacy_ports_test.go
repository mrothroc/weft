package sqliteguard

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestMaintenanceSessionRefusesLegacyMutationPorts(t *testing.T) {
	for _, port := range []string{"advance", "record", "receipt"} {
		t.Run(port, func(t *testing.T) {
			owner, plan, request := maintenanceSessionFixture(t)
			if _, err := owner.db.Exec(`CREATE TABLE records(migration_id TEXT, source_identity TEXT, source_kind TEXT, source_id TEXT, decision_id TEXT, source_ordinal INTEGER, original BLOB, PRIMARY KEY(migration_id, source_identity, source_kind, source_id))`); err != nil {
				t.Fatal(err)
			}
			owner.config.Records = "records"
			session, err := owner.BeginSession(t.Context(), plan, request)
			if err != nil {
				t.Fatal(err)
			}
			switch port {
			case "advance":
				err = session.Advance(t.Context(), "staging")
			case "record":
				err = session.Record(t.Context(), Record{Kind: "intent", SourceIdentity: "source", SourceID: "intent", DecisionID: "question", Original: json.RawMessage(`{}`)})
			case "receipt":
				err = session.Receipt(t.Context(), Receipt{Kind: "inventory", StepID: "legacy", TargetID: "source", CommandDigest: strings.Repeat("b", 64), Original: json.RawMessage(`{}`)})
			}
			if !errors.Is(err, ErrConflict) {
				t.Fatal("legacy port bypassed the transport checkpoint flow", err)
			}
			state, err := session.State(t.Context())
			if err != nil || state.Phase != "maintenance" {
				t.Fatal(state, err)
			}
			var records, receipts int
			if err = owner.db.QueryRow(`SELECT count(*) FROM records`).Scan(&records); err != nil {
				t.Fatal(err)
			}
			if err = owner.db.QueryRow(`SELECT count(*) FROM receipts WHERE step_id='legacy'`).Scan(&receipts); err != nil {
				t.Fatal(err)
			}
			if records != 0 || receipts != 0 {
				t.Fatal("legacy mutation escaped", records, receipts)
			}
		})
	}
}
