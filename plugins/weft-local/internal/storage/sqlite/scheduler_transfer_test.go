package sqlite

import (
	"errors"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"

	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestSchedulerFencing_TransferWriterOrderings(t *testing.T) {
	for _, first := range []string{"scheduler", "interactive"} {
		t.Run(first, func(t *testing.T) {
			s := newTestStore(t)
			task := sessionTask(t, s)
			now := time.Now().UTC()
			clock := func() time.Time { return now }
			a, _ := schedulerGrant(t, s, task.ID, clock)
			if _, err := s.UpdateSchedulerAcquisition(t.Context(), a, daemonproto.MethodSchedulerNack, 0, clock, func(tx storage.Store) error {
				return schedulerTestClaim(t.Context(), tx, task.ID, "", now)
			}); err != nil {
				t.Fatal(err)
			}
			var sequence int
			var name, path string
			if err := s.db.QueryRow("PRAGMA database_list").Scan(&sequence, &name, &path); err != nil {
				t.Fatal(err)
			}
			other, err := New(path, s.projectRoot, false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if err := other.Close(); err != nil {
					t.Errorf("close competing store: %v", err)
				}
			})
			entered, resume := make(chan struct{}), make(chan struct{})
			mutate := func(tx storage.Store) error {
				return schedulerTestClaim(t.Context(), tx, task.ID, "daemon", now.Add(time.Second))
			}
			admit := func(store *SQLiteStore, holder string, callback func(storage.Store) error) error {
				if holder == "interactive" {
					return store.WithTaskLifecycleAdmission(t.Context(), task.ID, "claim", callback)
				}
				_, _, err := store.GrantSchedulerAcquisition(t.Context(), task.ID, s.projectRoot, "daemon", time.Minute, clock, callback)
				return err
			}
			winner := make(chan error, 1)
			go func() {
				winner <- admit(s, first, func(tx storage.Store) error {
					if err := mutate(tx); err != nil {
						return err
					}
					close(entered) // Claim changed, head publication/commit still pending.
					<-resume
					return nil
				})
			}()
			select {
			case <-entered:
			case err := <-winner:
				t.Fatal("first admission failed before barrier", err)
			}
			second := "scheduler"
			if first == second {
				second = "interactive"
			}
			loser := make(chan error, 1)
			started := make(chan struct{})
			called := false
			go func() {
				close(started)
				loser <- admit(other, second, func(tx storage.Store) error { called = true; return mutate(tx) })
			}()
			<-started
			close(resume)
			if err = <-winner; err != nil {
				t.Fatal("first writer did not publish its claim and head", err)
			}
			err = <-loser
			if err == nil || called {
				t.Fatalf("competing %s admission reached callback or succeeded: called=%t err=%v", second, called, err)
			}
			var refusal *transport.ProtocolError
			if !errors.As(err, &refusal) || (refusal.ErrorKind() != daemonproto.ErrorKindLifecycleFenced && refusal.ErrorKind() != daemonproto.ErrorKindLifecycleConflict) {
				t.Fatal("loser failed before ownership admission", err)
			}
			if err = s.WithTx(t.Context(), func(store storage.Store) error {
				owner := store.(*txStore)
				h, err := owner.executionHead(t.Context(), task.ID)
				if err != nil {
					return err
				}
				if h.holder != first || h.handle.Generation != "2" {
					t.Errorf("transfer lost the first writer's head: holder=%s generation=%s", h.holder, h.handle.Generation)
				}
				return owner.validateExecutionClaim(t.Context(), h)
			}); err != nil {
				t.Fatal("claim and head did not commit together", err)
			}
		})
	}
}
