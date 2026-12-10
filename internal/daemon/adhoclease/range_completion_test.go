package adhoclease_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease"
)

type scopedTerminalAuthority interface {
	SubmitRangeTerminal(context.Context, adhoclease.Grant, adhoclease.Operation, func(*sql.Conn) error) error
}

func TestRangeCompletionSealAndReceiptAreAtomic(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	f := newFixture(t)
	g := f.grant(t)
	a, ok := any(f.store).(scopedTerminalAuthority)
	if !ok {
		t.Fatal("atomic scoped terminal authority unavailable")
	}
	op := operation(t, "complete")
	rejected := errors.New("seal refused")
	err := a.SubmitRangeTerminal(t.Context(), g, op, func(conn *sql.Conn) error {
		if _, err := conn.ExecContext(t.Context(), `CREATE TABLE range_atomic_probe(value TEXT)`); err != nil {
			return err
		}
		return rejected
	})
	if !errors.Is(err, rejected) {
		t.Fatalf("seal refusal=%v", err)
	}
	var count int
	if err = f.db.QueryRow(`SELECT count(*) FROM adhoc_operations WHERE operation_id=?`, op.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("receipt committed without seal: %d %v", count, err)
	}
	if err = f.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name='range_atomic_probe'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("seal committed without receipt: %d %v", count, err)
	}
	if err = a.SubmitRangeTerminal(t.Context(), g, op, func(*sql.Conn) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err = f.store.ReadReceipt(t.Context(), g, op); err != nil {
		t.Fatal(err)
	}
	called := false
	if err = a.SubmitRangeTerminal(t.Context(), g, operation(t, "complete"), func(*sql.Conn) error { called = true; return nil }); err == nil || called {
		t.Fatal("second terminal crossed fence", err)
	}
}
func TestRangeCompletionCannotSealAfterFence(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	f := newFixture(t)
	g := f.grant(t)
	a, ok := any(f.store).(scopedTerminalAuthority)
	if !ok {
		t.Fatal("atomic scoped terminal authority unavailable")
	}
	if err := f.store.Fence(t.Context(), g); err != nil {
		t.Fatal(err)
	}
	called := false
	err := a.SubmitRangeTerminal(t.Context(), g, operation(t, "complete"), func(*sql.Conn) error { called = true; return nil })
	if err == nil || called {
		t.Fatal("sealed after fence", err)
	}
}

func TestRangeCompletionRechecksExpiryInsideTransaction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	f := newFixture(t)
	g := f.grant(t)
	checks := 0
	hook := func() {
		checks++
		if checks == 2 {
			f.clock.Add(int64(2 * time.Second))
		}
	}
	f.onNow.Store(&hook)
	called := false
	err := f.store.SubmitRangeTerminal(t.Context(), g, operation(t, "complete"), func(*sql.Conn) error { called = true; return nil })
	if err == nil || called {
		t.Fatalf("expired scoped commit admitted: called=%v err=%v", called, err)
	}
}

func TestRangeReleaseReceiptRequiredForEligibility(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	f := newFixture(t)
	f.request.TaskRef = "item"
	g := f.grant(t)
	ctx := t.Context()
	b, err := f.store.RequestTaskBinding(ctx, g, "fixture-owner", "fixture-store", "author")
	if err != nil {
		t.Fatal(err)
	}
	reserve := operation(t, "reserve")
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(f.store.RecordIntent(ctx, g, reserve, adhoclease.Acquiring))
	must(f.store.WithGrantEffect(ctx, g, reserve, adhoclease.Acquiring, func() error { return nil }))
	must(f.store.Confirm(ctx, g, reserve, f.store.Receipt(g, reserve)))
	must(f.store.RememberTaskReservation(ctx, g, b, reserve, []byte(`{}`)))
	must(f.store.ActivateTaskBinding(ctx, g, b))
	terminal, release := operation(t, "complete"), operation(t, "release")
	if err = f.store.SubmitRangeTerminal(ctx, g, terminal, func(*sql.Conn) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err = f.store.CloseTaskIntent(ctx, g, b); err != nil {
		t.Fatal(err)
	}
	if err = f.store.Fence(ctx, g); err != nil {
		t.Fatal(err)
	}
	called := false
	acknowledge := func(*sql.Conn) error { called = true; return nil }
	receipt := f.store.Receipt(g, terminal)
	if err = f.store.SettleRange(ctx, g, b, receipt, release, acknowledge); err == nil || called {
		t.Fatal("missing release receipt granted eligibility", called, err)
	}
	must(f.store.RecordIntent(ctx, g, release, adhoclease.Recovery))
	must(f.store.WithGrantEffect(ctx, g, release, adhoclease.Recovery, func() error { return nil }))
	must(f.store.Confirm(ctx, g, release, f.store.Receipt(g, release)))
	must(f.store.FinishTaskBinding(ctx, g, b, release, []byte(`{}`)))
	if err = f.store.SettleRange(ctx, g, b, receipt, release, acknowledge); err != nil || !called {
		t.Fatal("acknowledged release refused", called, err)
	}
	for _, fault := range []string{"terminal", "release", "binding"} {
		badTerminal, badRelease, badBinding := receipt, release, b
		switch fault {
		case "terminal":
			badTerminal.Digest = "foreign"
		case "release":
			badRelease.Digest = "foreign"
		case "binding":
			badBinding.ActorID = "foreign"
		}
		called = false
		if err = f.store.SettleRange(ctx, g, badBinding, badTerminal, badRelease, acknowledge); err == nil || called {
			t.Fatal("foreign settlement granted eligibility", fault, called, err)
		}
	}
}
