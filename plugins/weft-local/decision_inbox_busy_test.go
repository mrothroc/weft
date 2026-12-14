package weftlocal

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"

	"wefthq.dev/weft/internal/daemon/escalation"
)

func TestDecisionInboxBusyReturnsTypedRefusalWithinDeadline(t *testing.T) {
	p, path := rootEscalationPlugin(t)
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	store, err := escalation.NewStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Error(err)
		}
	}()
	if _, err = tx.ExecContext(t.Context(), "UPDATE decision_inbox SET question=question"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer cancel()
	rows, err := p.PendingEscalations(ctx, "")
	var pe *ProtocolError
	if rows != nil || !errors.As(err, &pe) || pe.Code != "CONFLICT" || pe.ErrorKind() != "decision_inbox_busy" || pe.Details["store"] != "daemon.db/decision_inbox" || ctx.Err() != nil {
		t.Fatalf("expected typed daemon contention before deadline, rows=%v err=%v parent=%v", rows, err, ctx.Err())
	}
	var busy *escalation.DecisionInboxBusyError
	if !errors.As(err, &busy) || busy.Store != escalation.InboxStore || busy.RemainingBudgetMS != 0 || pe.Details["remaining_budget_ms"] != int64(0) {
		t.Fatalf("budget or cause lost: %v %+v", err, pe.Details)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if rows, err = p.PendingEscalations(t.Context(), ""); err != nil || len(rows) != 0 {
		t.Fatalf("after release %v %v", rows, err)
	}
}

func TestInboxSDLCGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		entered, release := make(chan struct{}), make(chan struct{})
		sentinel := errors.New("first open")
		lazy := storeinit.NewLazyHandle(func() (storage.Store, error) { close(entered); <-release; return nil, sentinel }, nil)
		done := make(chan error, 1)
		go func() { _, err := lazy.Resolve(); done <- err }()
		<-entered
		ctx, cancel := escalation.WithInboxBudget(t.Context())
		defer cancel()
		_, err := lazy.ResolveContext(ctx)
		close(release)
		if first := <-done; !errors.Is(first, sentinel) {
			t.Fatal(first)
		}
		var busy *escalation.DecisionInboxBusyError
		var pe *ProtocolError
		if !errors.As(err, &busy) || busy.Store != "sdlc.db" || busy.RemainingBudgetMS != 0 || !errors.As(protocolizeError(err, "task"), &pe) || pe.ErrorKind() != "decision_inbox_busy" {
			t.Fatalf("lazy SDLC refusal: %v %v", err, pe)
		}
	})
}
