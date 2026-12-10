package sqlite

import (
	"context"
	"errors"
	"strings"
	"testing"

	nativeSQLite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

// foreignWriter opens a second handle on the store's database file: its own
// connection and its own WAL view, as another process has. Its writes return
// at once instead of waiting, so a held writer shows up as SQLITE_BUSY.
func foreignWriter(t *testing.T, s *SQLiteStore, projectID string) func() error {
	t.Helper()
	ctx := context.Background()
	foreign, err := New(s.dbPath, s.projectRoot, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = foreign.Close() })
	conn, err := foreign.DB().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if _, err := conn.ExecContext(ctx, "PRAGMA busy_timeout=0"); err != nil {
		t.Fatal(err)
	}
	return func() error {
		_, err := conn.ExecContext(ctx, "UPDATE projects SET name=? WHERE id=?", "foreign write", projectID)
		return err
	}
}

func isBusy(err error) bool {
	var native *nativeSQLite.Error
	return errors.As(err, &native) && native.Code()&0xff == sqlite3.SQLITE_BUSY
}

// A transaction that reads and then writes, with no reservation call of its
// own, must not lose to a commit that lands between the two. WithTx takes the
// writer before the callback, so the competing write is the one that waits.
func TestWithTxReadThenWriteSurvivesConcurrentCommit(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "p"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "before"})
	if err != nil {
		t.Fatal(err)
	}
	write := foreignWriter(t, s, project.ID)

	var foreignErr error
	title := "after"
	err = s.WithTx(ctx, func(tx storage.Store) error {
		if _, err := tx.GetTask(ctx, task.ID); err != nil {
			return err
		}
		foreignErr = write()
		_, err := tx.UpdateProject(ctx, project.ID, model.UpdateProject{Name: &title})
		return err
	})
	if err != nil {
		t.Fatalf("read-then-write transaction failed (competing write: %v): %v", foreignErr, err)
	}
	if !isBusy(foreignErr) {
		t.Fatalf("the competing write must find the writer held, got %v", foreignErr)
	}
	got, err := s.GetProject(ctx, project.ID)
	if err != nil || got.Name != title {
		t.Fatalf("project = %+v, %v", got, err)
	}
	if err := write(); err != nil {
		t.Fatalf("competing write after commit: %v", err)
	}
}

func txFixture(t *testing.T) (*SQLiteStore, *model.Project) {
	t.Helper()
	s := newTestStore(t)
	project, err := s.CreateProject(t.Context(), model.CreateProject{Name: "p"})
	if err != nil {
		t.Fatal(err)
	}
	return s, project
}

// The explicit optimistic transaction keeps the deferred snapshot: the same
// interleaving that WithTx survives is reported to it as a busy snapshot.
func TestOptimisticTxSeesConcurrentCommitAsConflict(t *testing.T) {
	ctx := t.Context()
	s, project := txFixture(t)
	write := foreignWriter(t, s, project.ID)
	name := "mine"
	var foreignErr error
	err := storage.OptimisticTx(ctx, s, func(tx storage.Store) error {
		if _, err := tx.GetProject(ctx, project.ID); err != nil {
			return err
		}
		foreignErr = write()
		_, err := tx.UpdateProject(ctx, project.ID, model.UpdateProject{Name: &name})
		return err
	})
	if foreignErr != nil {
		t.Fatalf("no writer is held before the first write, so the competing write must commit: %v", foreignErr)
	}
	if !isBusy(err) {
		t.Fatalf("want a busy conflict, got %v", err)
	}
}

func TestReadTxRefusesWritesAndLeavesTheStoreWritable(t *testing.T) {
	ctx := t.Context()
	s, project := txFixture(t)
	name := "written in a read transaction"
	err := storage.ReadTx(ctx, s, func(tx storage.Store) error {
		if _, err := tx.GetProject(ctx, project.ID); err != nil {
			return err
		}
		_, err := tx.UpdateProject(ctx, project.ID, model.UpdateProject{Name: &name})
		return err
	})
	if !errors.Is(err, model.ErrInvalid) || !strings.Contains(err.Error(), "storage.ReadTx") {
		t.Fatalf("want a refusal naming storage.ReadTx, got %v", err)
	}
	got, err := s.GetProject(ctx, project.ID)
	if err != nil || got.Name != "p" {
		t.Fatalf("the refused write must leave the row unchanged: %+v, %v", got, err)
	}
	// The connection must not stay read-only once the transaction is over.
	after := "written afterwards"
	if _, err := s.UpdateProject(ctx, project.ID, model.UpdateProject{Name: &after}); err != nil {
		t.Fatalf("write after a read transaction: %v", err)
	}
	if err := s.WithTx(ctx, func(tx storage.Store) error {
		_, err := tx.UpdateProject(ctx, project.ID, model.UpdateProject{Name: &name})
		return err
	}); err != nil {
		t.Fatalf("write transaction after a read transaction: %v", err)
	}
}

func TestReadTxCancelledMidwayLeavesTheStoreWritable(t *testing.T) {
	s, project := txFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	err := storage.ReadTx(ctx, s, func(tx storage.Store) error {
		if _, err := tx.GetProject(ctx, project.ID); err != nil {
			return err
		}
		cancel()
		return ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want the cancellation, got %v", err)
	}
	name := "after cancel"
	if _, err := s.UpdateProject(t.Context(), project.ID, model.UpdateProject{Name: &name}); err != nil {
		t.Fatalf("write after a cancelled read transaction: %v", err)
	}
}

// ReadTx gives one snapshot and never takes the writer: a competing write
// commits while it is open, and the transaction still reads its first view.
func TestReadTxHoldsOneSnapshotWithoutTheWriter(t *testing.T) {
	ctx := t.Context()
	s, project := txFixture(t)
	write := foreignWriter(t, s, project.ID)
	err := storage.ReadTx(ctx, s, func(tx storage.Store) error {
		if _, err := tx.GetProject(ctx, project.ID); err != nil {
			return err
		}
		if err := write(); err != nil {
			t.Errorf("a read transaction must not hold the writer: %v", err)
		}
		again, err := tx.GetProject(ctx, project.ID)
		if err != nil {
			return err
		}
		if again.Name != "p" {
			t.Errorf("snapshot moved: %q", again.Name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

type noSnapshotStore struct{ storage.Store }

func TestSnapshotTransactionsRefuseAStoreWithoutTheCapability(t *testing.T) {
	entered := func(storage.Store) error { t.Error("callback entered"); return nil }
	for name, open := range map[string]func(context.Context, storage.TxStore, func(storage.Store) error) error{"ReadTx": storage.ReadTx, "OptimisticTx": storage.OptimisticTx} {
		if err := open(t.Context(), noSnapshotStore{}, entered); !errors.Is(err, model.ErrServiceUnavailable) {
			t.Errorf("%s: want ErrServiceUnavailable, got %v", name, err)
		}
	}
}

// A store that cannot take the writer refuses a write transaction before the
// callback runs; it serves a read transaction.
func TestWithTxRefusesAReadOnlyStoreBeforeTheCallback(t *testing.T) {
	ctx := t.Context()
	s, project := txFixture(t)
	readOnly, err := NewInspection(s.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = readOnly.Close() })
	if err := readOnly.WithTx(ctx, func(storage.Store) error { t.Error("callback entered"); return nil }); err == nil || !strings.Contains(err.Error(), "reserving the transaction writer") {
		t.Fatalf("want the reservation refusal, got %v", err)
	}
	if err := storage.ReadTx(ctx, readOnly, func(tx storage.Store) error {
		_, err := tx.GetProject(ctx, project.ID)
		return err
	}); err != nil {
		t.Fatalf("read transaction on a read-only store: %v", err)
	}
}
