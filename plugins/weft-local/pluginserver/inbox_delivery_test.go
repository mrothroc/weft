package pluginserver

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/escalation"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestInboxWorkerDeliveryBudget(t *testing.T) {
	s, root, p := seedUndeliveredOutbox(t)
	path := filepath.Join(root, ".weft", "daemon.db")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	readOutboxEscalations(t, root)
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err = db.Exec("BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	parent, stop := context.WithTimeout(t.Context(), 400*time.Millisecond)
	defer stop()
	ctx, cancel := escalation.WithInboxBudget(parent)
	defer cancel()
	detached, release := detachedRequest(ctx)
	defer release()
	err = deliverWorkerEscalation(detached, s, p)
	var busy *escalation.DecisionInboxBusyError
	if !errors.As(err, &busy) || parent.Err() != nil || busy.Store != escalation.InboxStore {
		t.Fatalf("detached: %v, parent %v", err, parent.Err())
	}
	var pe *transport.ProtocolError
	if !errors.As(bridgeError(weftlocal.InboxBusyProtocol(err)), &pe) || pe.ErrorKind() != "decision_inbox_busy" {
		t.Fatalf("bridge lost refusal: %v", pe)
	}
	if _, err = db.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	if err = deliverPendingSchedulerEscalation(t.Context(), s, p.PauseID); err != nil {
		t.Fatal(err)
	}
	if err = reconcileEscalations(s); err != nil {
		t.Fatal(err)
	}
	if rows := readOutboxEscalations(t, root); len(rows) != 1 {
		t.Fatalf("recovery rows: %d", len(rows))
	}
}

func TestInboxWorkerCreatorGate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		creator := &workerEscalationCreator{}
		creator.mu.Lock()
		defer creator.mu.Unlock()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		err := creator.CreateEscalation(ctx, "task", "question", nil, "", nil, "", "")
		var busy *escalation.DecisionInboxBusyError
		if !errors.As(err, &busy) || busy.RemainingBudgetMS != 0 || ctx.Err() != nil || creator.store != nil {
			t.Fatalf("creator gate: %v", err)
		}
	})
}

// Block after the real daemon open, before the real SDLC reservation.
// Only the SDLC writer that found an unconsumed intent enters the callback.
type inboxDeliveryBarrier struct {
	storage.EscalationOutboxStore
	opened, admit chan struct{}
	entered       chan<- struct{}
}

func (b inboxDeliveryBarrier) DeliverPendingEscalation(ctx context.Context, id string, deliver func(storage.PendingEscalation) error) error {
	close(b.opened)
	select {
	case <-b.admit:
	case <-ctx.Done():
		return ctx.Err()
	}
	return b.EscalationOutboxStore.DeliverPendingEscalation(ctx, id, func(p storage.PendingEscalation) error {
		b.entered <- struct{}{}
		return deliver(p)
	})
}

func TestWorkerOutboxConcurrentRecoveryWriterReservation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		expire bool
	}{{"competing delivery", false}, {"deadline", true}} {
		t.Run(tc.name, func(t *testing.T) {
			s, root, p := seedUndeliveredOutbox(t)
			path := filepath.Join(root, ".weft", "daemon.db")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			readOutboxEscalations(t, root)
			other, err := sqlite.New(filepath.Join(root, "escalate-crash.db"), root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := other.Close(); err != nil {
					t.Error(err)
				}
			}()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Second)
				defer cancel()
				entered := make(chan struct{}, 2)
				start := func(store storage.EscalationOutboxStore) (chan struct{}, <-chan error) {
					b := inboxDeliveryBarrier{store, make(chan struct{}), make(chan struct{}), entered}
					result := make(chan error, 1)
					go func() { result <- deliverWorkerEscalation(ctx, b, p) }()
					select {
					case <-b.opened:
					case err := <-result:
						t.Fatalf("delivery before open barrier: %v", err)
					}
					return b.admit, result
				}
				admitA, a := start(s)
				var admitB chan struct{}
				var b <-chan error
				if !tc.expire {
					admitB, b = start(other)
				}

				// Model a competing initializeOwnerSchema writer after both opens.
				holder, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if err := holder.Close(); err != nil {
						t.Error(err)
					}
				}()
				holder.SetMaxOpenConns(1)
				if _, err = holder.Exec("BEGIN IMMEDIATE"); err != nil {
					t.Fatal(err)
				}
				active := true
				defer func() {
					if active {
						if _, err := holder.Exec("ROLLBACK"); err != nil {
							t.Error(err)
						}
					}
				}()
				close(admitA)
				select {
				case <-entered:
				case err := <-a:
					t.Fatalf("first callback never entered: %v", err)
				}
				if admitB != nil {
					close(admitB)
				}
				synctest.Wait()
				if tc.expire {
					err := <-a
					var busy *escalation.DecisionInboxBusyError
					if !errors.As(err, &busy) || busy.Store != escalation.InboxStore || busy.RemainingBudgetMS != 0 || ctx.Err() != nil {
						t.Fatalf("reservation expiry: %v, parent %v", err, ctx.Err())
					}
				} else {
					select {
					case err := <-a:
						t.Fatalf("first delivery returned under initializer: %v", err)
					case err := <-b:
						t.Fatalf("second delivery returned under initializer: %v", err)
					default:
					}
				}
				if _, err = holder.Exec("ROLLBACK"); err != nil {
					t.Fatal(err)
				}
				active = false
				if !tc.expire {
					first, second := <-a, <-b
					if first != nil || second != nil {
						t.Fatalf("delivery failures: %v, %v", first, second)
					}
				}
				if len(entered) != 0 {
					t.Fatal("delivery callback replayed")
				}
			})
			if tc.expire {
				if n := outboxCount(t, s, false); n != 1 || len(readOutboxEscalations(t, root)) != 0 {
					t.Fatalf("partial delivery, pending=%d", n)
				}
				if err := deliverWorkerEscalation(t.Context(), s, p); err != nil {
					t.Fatal(err)
				}
			}
			rows := readOutboxEscalations(t, root)
			if len(rows) != 1 || rows[0].ID == "" || rows[0].TaskID != p.TaskID || rows[0].Metadata[storage.EscalationPauseIDKey] != p.PauseID || outboxCount(t, s, true) != 1 || outboxCount(t, s, false) != 0 {
				t.Fatalf("expected one consumed pause %s and one matching row, got %v", p.PauseID, rows)
			}
		})
	}
}
