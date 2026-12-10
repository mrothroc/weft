package sqlite

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestAdhocGuardPreservesStoredLocatorWithSymlinkRoot(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	project, err := s.CreateProject(ctx, model.CreateProject{Name: "locator fixture"})
	if err != nil {
		t.Fatal(err)
	}
	task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "locator fixture"})
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	physical, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "linked-source")
	if err := os.Symlink(physical, alias); err != nil {
		t.Fatal(err)
	}
	for _, locator := range []string{filepath.Join(physical, ".weft", "daemon.db"), filepath.Join(physical, "custom-authority.db")} {
		t.Run(filepath.Base(locator), func(t *testing.T) {
			p := daemonproto.TaskAdhocParams{Intent: daemonproto.TaskAdhocIntent{Authority: daemonproto.TaskAdhocAuthority{TaskRef: task.ID, SourceRoot: alias, AuthorityID: "authority", Run: executor.RunBinding{RunID: "run", Attempt: 1, Lease: executor.LeaseRef{Token: "token", Generation: "generation"}}}, BindingID: "binding", ReservationID: "reservation", ActorID: "actor"}, Operation: daemonproto.TaskAdhocOperation{ID: "operation", Digest: "digest"}}
			if err := s.WithTx(ctx, func(tx storage.Store) error {
				if err := ReserveAdhocGuard(ctx, tx, p, locator); err != nil {
					return err
				}
				if _, err := RequireAdhocGuard(ctx, tx, p); err != nil {
					return err
				}
				stale := p
				stale.Intent.Authority.Run.Lease.Generation = "stale"
				if _, err := RequireAdhocGuard(ctx, tx, stale); !errors.Is(err, model.ErrConflict) {
					t.Fatalf("stale generation matched: %v", err)
				}
				if err := SetAdhocGuardPhase(ctx, tx, p, "active"); err != nil {
					return err
				}

				var stored string
				q, err := completionSQL(tx)
				if err != nil {
					return err
				}
				if err := q.QueryRowContext(ctx, "SELECT authority_locator FROM adhoc_task_guards WHERE binding_id=?", p.Intent.BindingID).Scan(&stored); err != nil {
					return err
				}
				if stored != locator {
					t.Fatalf("stored locator changed: %q want %q", stored, locator)
				}
				current, err := tx.GetTask(ctx, task.ID)
				if err != nil {
					return err
				}
				actor := "actor"
				scoped := AdhocMutationContext(ctx, p.Intent.BindingID)
				if _, err := tx.UpdateTask(scoped, task.ID, model.UpdateTaskData{LockedBy: &actor, ExpectedUpdatedAt: &current.UpdatedAt}); err != nil {
					return err
				}
				return ReleaseAdhocGuard(scoped, tx, p)
			}); err != nil {
				t.Fatalf("stored locator stranded guard: %v", err)
			}
		})
	}
}
