package sqlite

import (
	"errors"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func adhocGuardHelperFixture(t *testing.T) (*SQLiteStore, daemonproto.TaskAdhocParams, string) {
	t.Helper()
	s := newTestStore(t)
	project, err := s.CreateProject(t.Context(), model.CreateProject{Name: "guard fixture"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "guard fixture"})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	p := daemonproto.TaskAdhocParams{Intent: daemonproto.TaskAdhocIntent{Authority: daemonproto.TaskAdhocAuthority{TaskRef: task.ID, SourceRoot: root, AuthorityID: "authority", Run: executor.RunBinding{RunID: "run", Attempt: 1, Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}}, BindingID: "binding", ReservationID: "reservation", ActorID: "actor"}, Operation: daemonproto.TaskAdhocOperation{ID: "operation", Digest: "digest"}}
	return s, p, filepath.Join(root, ".weft", "daemon.db")
}
func TestReserveAdhocExistingGuardReturnsConflict(t *testing.T) {
	s, p, locator := adhocGuardHelperFixture(t)
	if err := s.WithTx(t.Context(), func(tx storage.Store) error {
		if err := ReserveAdhocGuard(t.Context(), tx, p, locator); err != nil {
			return err
		}
		err := ReserveAdhocGuard(t.Context(), tx, p, locator)
		if !errors.Is(err, model.ErrConflict) {
			t.Errorf("duplicate guard lost conflict type: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
func TestReleaseAdhocGuardScopesValidatedBinding(t *testing.T) {
	s, p, locator := adhocGuardHelperFixture(t)
	if err := s.WithTx(t.Context(), func(tx storage.Store) error {
		ctx := t.Context()
		if err := ReserveAdhocGuard(ctx, tx, p, locator); err != nil {
			return err
		}
		task, err := tx.GetTask(ctx, p.Intent.Authority.TaskRef)
		if err != nil {
			return err
		}
		actor := p.Intent.ActorID
		if _, err := tx.UpdateTask(AdhocMutationContext(ctx, p.Intent.BindingID), task.ID, model.UpdateTaskData{LockedBy: &actor, ExpectedUpdatedAt: &task.UpdatedAt}); err != nil {
			return err
		}
		stale := p
		stale.Intent.Authority.Run.Lease.Generation = "stale"
		if err := ReleaseAdhocGuard(ctx, tx, stale); !errors.Is(err, model.ErrConflict) {
			t.Fatalf("stale release admitted: %v", err)
		}
		if err := ReleaseAdhocGuard(ctx, tx, p); err != nil {
			return err
		}
		task, err = tx.GetTask(ctx, task.ID)
		if err != nil {
			return err
		}
		if task.LockedBy != "" {
			t.Fatal("release kept task lock")
		}
		if _, err := RequireAdhocGuard(ctx, tx, p); !errors.Is(err, model.ErrConflict) {
			t.Fatal("release kept guard")
		}
		return nil
	}); err != nil {
		t.Fatalf("bare-context release refused valid binding: %v", err)
	}
}
func TestAdhocStoreIDInsideTransaction(t *testing.T) {
	s, _, _ := adhocGuardHelperFixture(t)
	expected, err := AdhocStoreID(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WithTx(t.Context(), func(tx storage.Store) error {
		actual, err := AdhocStoreID(t.Context(), tx)
		if err != nil {
			return err
		}
		if actual != expected {
			t.Fatalf("transaction identity changed: %q want %q", actual, expected)
		}
		return nil
	}); err != nil {
		t.Fatalf("store identity opened nested transaction: %v", err)
	}
}
