package adhoclease_test

import (
	"errors"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

// TestReviewActivateTaskBindingRefusesConcurrentRevocation pins that the
// surviving acquiring->active path observes a revocation that lands after its
// acquiring-state read but before its write, without a partial commit.
func TestReviewActivateTaskBindingRefusesConcurrentRevocation(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "opaque-reference"
	g := f.grant(t)
	reserve := operation(t, "reserve")
	if err := f.store.RecordIntent(t.Context(), g, reserve, adhoclease.Acquiring); err != nil {
		t.Fatal(err)
	}
	binding, err := f.store.RequestTaskBinding(t.Context(), g, "fixture-owner", "fixture-store", "fixture-actor")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WithGrantEffect(t.Context(), g, reserve, adhoclease.Acquiring, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Confirm(t.Context(), g, reserve, f.store.Receipt(g, reserve)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RememberTaskReservation(t.Context(), g, binding, reserve, []byte(`{"fixture_policy_receipt":true}`)); err != nil {
		t.Fatal(err)
	}
	var fired atomic.Bool
	hook := func() {
		if !fired.CompareAndSwap(false, true) {
			return
		}
		if _, err := f.db.ExecContext(t.Context(), "UPDATE adhoc_grants SET state='revoking' WHERE lease_token=?", g.Run.Lease.Token); err != nil {
			t.Errorf("concurrent revocation: %v", err)
		}
	}
	f.onNow.Store(&hook)
	err = f.store.ActivateTaskBinding(t.Context(), g, binding)
	f.onNow.Store(nil)
	if !fired.Load() {
		t.Fatal("control: the target-state flip never ran")
	}
	if !errors.Is(err, adhoclease.ErrConflict) {
		t.Fatalf("ActivateTaskBinding admitted a revoking grant: %v", err)
	}
	var state string
	if err := f.db.QueryRow("SELECT state FROM adhoc_grants WHERE lease_token=?", g.Run.Lease.Token).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "revoking" {
		t.Fatalf("grant state = %q, want revoking", state)
	}
	var phase string
	if err := f.db.QueryRow("SELECT phase FROM adhoc_task_bindings WHERE binding_id=?", binding.ID).Scan(&phase); err != nil {
		t.Fatal(err)
	}
	if phase == "active" {
		t.Fatalf("binding partially committed: phase = %q", phase)
	}
}

// TestReviewTerminalEffectNullSelectionIsConflict pins that a NULL terminal
// selection is a typed conflict rather than an untyped driver scan error.
func TestReviewTerminalEffectNullSelectionIsConflict(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "opaque-reference"
	g := f.grant(t)
	reserve := operation(t, "reserve")
	if err := f.store.RecordIntent(t.Context(), g, reserve, adhoclease.Acquiring); err != nil {
		t.Fatal(err)
	}
	binding, err := f.store.RequestTaskBinding(t.Context(), g, "fixture-owner", "fixture-store", "fixture-actor")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WithGrantEffect(t.Context(), g, reserve, adhoclease.Acquiring, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Confirm(t.Context(), g, reserve, f.store.Receipt(g, reserve)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RememberTaskReservation(t.Context(), g, binding, reserve, []byte(`{"fixture_policy_receipt":true}`)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.ActivateTaskBinding(t.Context(), g, binding); err != nil {
		t.Fatal(err)
	}
	terminal := operation(t, "complete")
	if err := f.store.PrepareRemoteTerminal(t.Context(), g, terminal); err != nil {
		t.Fatal(err)
	}
	if _, err := f.db.Exec("UPDATE adhoc_grants SET terminal_operation_id=NULL WHERE lease_token=?", g.Run.Lease.Token); err != nil {
		t.Fatal(err)
	}
	err = f.store.WithGrantEffect(t.Context(), g, terminal, adhoclease.Settling, func() error {
		t.Error("physical effect admitted without a terminal selection")
		return nil
	})
	if !errors.Is(err, adhoclease.ErrConflict) {
		t.Fatalf("NULL terminal selection was not a typed conflict: %v", err)
	}
}

// TestReviewRememberReservationAfterActivationIsConflict pins that a binding
// already activated cannot be re-reserved silently.
func TestReviewRememberReservationReplayAfterActivation(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "opaque-reference"
	g := f.grant(t)
	reserve := operation(t, "reserve")
	if err := f.store.RecordIntent(t.Context(), g, reserve, adhoclease.Acquiring); err != nil {
		t.Fatal(err)
	}
	binding, err := f.store.RequestTaskBinding(t.Context(), g, "fixture-owner", "fixture-store", "fixture-actor")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.WithGrantEffect(t.Context(), g, reserve, adhoclease.Acquiring, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Confirm(t.Context(), g, reserve, f.store.Receipt(g, reserve)); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RememberTaskReservation(t.Context(), g, binding, reserve, []byte(`{"fixture_policy_receipt":true}`)); err != nil {
		t.Fatal("control: first reservation must succeed:", err)
	}
	if err := f.store.ActivateTaskBinding(t.Context(), g, binding); err != nil {
		t.Fatal(err)
	}
	// Exact receipt recovery replays the same acknowledged reservation.
	if err := f.store.RememberTaskReservation(t.Context(), g, binding, reserve, []byte(`{"fixture_policy_receipt":true}`)); err != nil {
		t.Fatalf("exact reservation replay after activation refused: %v", err)
	}
	// A binding that recorded a different reservation is never silently re-reserved.
	if _, err := f.db.ExecContext(t.Context(), "UPDATE adhoc_task_bindings SET reservation_digest='other' WHERE binding_id=?", binding.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RememberTaskReservation(t.Context(), g, binding, reserve, []byte(`{"fixture_policy_receipt":true}`)); !errors.Is(err, adhoclease.ErrConflict) {
		t.Fatalf("activated binding with a different reservation was re-reserved: %v", err)
	}
}

// TestReviewRequestTaskBindingErrorReturnsZero pins that an error never returns
// a populated binding for a caller to trust.
func TestReviewRequestTaskBindingErrorReturnsZero(t *testing.T) {
	f := newFixture(t)
	f.request.TaskRef = "opaque-reference"
	g := f.grant(t)
	binding, err := f.store.RequestTaskBinding(t.Context(), g, "", "fixture-store", "fixture-actor")
	if err == nil {
		t.Fatal("empty owner admitted")
	}
	if binding != (adhoclease.TaskBinding{}) {
		t.Fatalf("error returned a populated binding: %+v", binding)
	}
}

// TestReviewRememberReservationNullDigestOnlyBeforeRecording pins where a
// recorded-reservation-less replay is legitimate. Activation requires a
// recorded reservation, so an active binding with no digest is refused; a
// binding held before its reservation receipt was recorded is crash recovery.
func TestReviewRememberReservationNullDigestOnlyBeforeRecording(t *testing.T) {
	setup := func(t *testing.T) (*fixture, adhoclease.Grant, adhoclease.TaskBinding, adhoclease.Operation) {
		f := newFixture(t)
		f.request.TaskRef = "opaque-reference"
		g := f.grant(t)
		reserve := operation(t, "reserve")
		if err := f.store.RecordIntent(t.Context(), g, reserve, adhoclease.Acquiring); err != nil {
			t.Fatal(err)
		}
		binding, err := f.store.RequestTaskBinding(t.Context(), g, "fixture-owner", "fixture-store", "fixture-actor")
		if err != nil {
			t.Fatal(err)
		}
		if err := f.store.WithGrantEffect(t.Context(), g, reserve, adhoclease.Acquiring, func() error { return nil }); err != nil {
			t.Fatal(err)
		}
		if err := f.store.Confirm(t.Context(), g, reserve, f.store.Receipt(g, reserve)); err != nil {
			t.Fatal(err)
		}
		return f, g, binding, reserve
	}
	receipt := []byte(`{"fixture_policy_receipt":true}`)
	t.Run("active without digest", func(t *testing.T) {
		f, g, binding, reserve := setup(t)
		if err := f.store.RememberTaskReservation(t.Context(), g, binding, reserve, receipt); err != nil {
			t.Fatal(err)
		}
		if err := f.store.ActivateTaskBinding(t.Context(), g, binding); err != nil {
			t.Fatal(err)
		}
		if _, err := f.db.ExecContext(t.Context(), "UPDATE adhoc_task_bindings SET reservation_digest=NULL WHERE binding_id=?", binding.ID); err != nil {
			t.Fatal(err)
		}
		if err := f.store.RememberTaskReservation(t.Context(), g, binding, reserve, receipt); !errors.Is(err, adhoclease.ErrConflict) {
			t.Fatalf("active binding without a recorded reservation was accepted: %v", err)
		}
	})
	t.Run("held before recording", func(t *testing.T) {
		f, g, binding, reserve := setup(t)
		if err := f.store.HoldTaskBinding(t.Context(), g, binding, "receipt lost"); err != nil {
			t.Fatal(err)
		}
		if err := f.store.RememberTaskReservation(t.Context(), g, binding, reserve, receipt); err != nil {
			t.Fatalf("crash recovery replay on a held binding refused: %v", err)
		}
	})
}
