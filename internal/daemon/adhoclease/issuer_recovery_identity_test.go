//go:build darwin || linux

package adhoclease_test

import (
	"database/sql"
	"errors"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/sqliteguard"
)

func TestBindingDispatcherIdentityInsertedConfirmed(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "task"
	g := f.grant(t)
	const kind = "dispatcher_identity"
	// Reject the write itself, even if a later statement in the transaction
	// would overwrite its state before another connection could observe it.
	if _, err := f.db.Exec(`CREATE TRIGGER fixture_identity_starts_confirmed BEFORE INSERT ON adhoc_operations
		WHEN NEW.kind='dispatcher_identity' AND NEW.state<>'confirmed'
		BEGIN SELECT RAISE(ABORT,'dispatcher identity inserted unconfirmed'); END`); err != nil {
		t.Fatal(err)
	}
	b, err := f.store.RequestTaskBinding(t.Context(), g, "owner", "store", "actor")
	if err != nil {
		t.Fatal(err)
	}
	var state, operationID, digest, created, confirmed, payloadType string
	err = f.db.QueryRow(`SELECT state,operation_id,request_digest,created_at,COALESCE(confirmed_at,''),typeof(payload)
		FROM adhoc_operations WHERE lease_token=? AND kind=?`, g.Run.Lease.Token, kind).
		Scan(&state, &operationID, &digest, &created, &confirmed, &payloadType)
	if errors.Is(err, sql.ErrNoRows) {
		t.Fatal("dispatcher identity was not inserted with the binding")
	}
	if err != nil || state != "confirmed" || payloadType != "blob" || confirmed == "" {
		t.Fatalf("dispatcher identity row state=%q confirmed=%q payload_type=%q: %v", state, confirmed, payloadType, err)
	}
	for _, value := range []string{g.Run.RunID, g.Run.Lease.Token, kind, operationID, digest, state, created, confirmed} {
		if !utf8.ValidString(value) {
			t.Fatal("dispatcher identity row contains malformed UTF-8 text")
		}
	}
	reserve, err := adhoclease.NewOperation("reserve", struct{}{})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.RecordIntent(t.Context(), g, reserve, adhoclease.Acquiring); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AbandonUnadmitted(t.Context(), g, b, reserve); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("DROP TRIGGER fixture_identity_starts_confirmed"); err != nil {
		t.Fatal(err)
	}
	observeClear(t, f)
	tx, err := f.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	with, err := sqliteguard.FingerprintScope(t.Context(), tx, []string{"adhoc_operations"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec("DELETE FROM adhoc_operations WHERE operation_id=?", operationID); err != nil {
		t.Fatal(err)
	}
	without, err := sqliteguard.FingerprintScope(t.Context(), tx, []string{"adhoc_operations"})
	if err != nil || with.SchemaDigest != without.SchemaDigest || with.LogicalDigest == without.LogicalDigest {
		t.Fatalf("identity row did not contribute to the logical fingerprint: %v", err)
	}
	t.Log("confirmed identity is included in the fingerprint and maintenance quiescence cleared")
}
