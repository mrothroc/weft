package adhoclease_test

import (
	"errors"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

// TestRememberTaskReservationReservedDigest pins that a reserved binding is not
// silently re-reserved with a different digest.
func TestRememberTaskReservationReservedDigest(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "opaque-reference"
	g := f.grant(t)
	prepare := func(value string) (adhoclease.Operation, []byte) {
		op, err := adhoclease.NewOperation("reserve", map[string]string{"value": value})
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.RecordIntent(t.Context(), g, op, adhoclease.Acquiring); err != nil {
			t.Fatal(err)
		}
		if err := f.store.WithGrantEffect(t.Context(), g, op, adhoclease.Acquiring, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		if err := f.store.Confirm(t.Context(), g, op, f.store.Receipt(g, op)); err != nil {
			t.Fatal(err)
		}
		return op, []byte(`{"fixture_policy_receipt":"` + value + `"}`)
	}
	first, firstReceipt := prepare("first")
	second, secondReceipt := prepare("second")
	binding, err := f.store.RequestTaskBinding(t.Context(), g, "fixture-owner", "fixture-store", "fixture-actor")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.RememberTaskReservation(t.Context(), g, binding, first, firstReceipt); err != nil {
		t.Fatal(err)
	}
	stored := func() (string, string) {
		t.Helper()
		var digest, receipt string
		if err := f.db.QueryRow("SELECT reservation_digest, plugin_receipt FROM adhoc_task_bindings WHERE binding_id=?", binding.ID).Scan(&digest, &receipt); err != nil {
			t.Fatal(err)
		}
		return digest, receipt
	}
	if err := f.store.RememberTaskReservation(t.Context(), g, binding, second, secondReceipt); !errors.Is(err, adhoclease.ErrConflict) {
		t.Fatalf("different reservation digest accepted while reserved: %v", err)
	}
	if digest, receipt := stored(); digest != first.Digest || receipt != string(firstReceipt) {
		t.Fatalf("reserved row rewritten: digest=%q receipt=%q", digest, receipt)
	}
	if err := f.store.RememberTaskReservation(t.Context(), g, binding, first, firstReceipt); err != nil {
		t.Fatalf("exact reservation replay refused: %v", err)
	}
	if digest, receipt := stored(); digest != first.Digest || receipt != string(firstReceipt) {
		t.Fatalf("replay changed the row: digest=%q receipt=%q", digest, receipt)
	}
}

func TestTaskBackedActivationNeedsReservedReceipt(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "opaque-reference"
	g := f.grant(t)
	binding, err := f.store.RequestTaskBinding(t.Context(), g, "fixture-owner", "fixture-store", "fixture-actor")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.ActivateTaskBinding(t.Context(), g, binding); err == nil {
		t.Fatal("uncoordinated task activation was accepted")
	}
	var state string
	if err := f.db.QueryRow("SELECT state FROM adhoc_grants WHERE lease_token=?", g.Run.Lease.Token).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "acquiring" {
		t.Fatalf("grant state = %q, want acquiring", state)
	}
}
