package service_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit"
	"wefthq.dev/weft/plugins/weft-local/internal/taskpolicy"
)

type releaseAdmissionStore struct {
	storage.Store
	read, resume chan struct{}
}

type releaseAdmissionTx struct {
	storage.Store
	storage.TaskReleaseAdditionStore
	read, resume chan struct{}
}

func (s releaseAdmissionStore) WithTx(ctx context.Context, fn func(storage.Store) error) error {
	return s.Store.WithTx(ctx, func(tx storage.Store) error {
		return fn(releaseAdmissionTx{tx, tx.(storage.TaskReleaseAdditionStore), s.read, s.resume})
	})
}

func (s releaseAdmissionTx) GetRelease(ctx context.Context, id string) (*model.Release, error) {
	row, err := s.Store.GetRelease(ctx, id)
	close(s.read)
	select {
	case <-s.resume:
		return row, err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestReleaseAdditionOrdersMembershipAndActivation(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	root := t.TempDir()
	path := filepath.Join(root, "releases.db")
	open := func() storage.Store {
		t.Helper()
		store, err := storeinit.OpenSQLite(path, root, false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = store.Close() })
		return store
	}
	primary, rival := open(), open()
	project, err := primary.CreateProject(ctx, model.CreateProject{Name: "Concurrent admission"})
	if err != nil {
		t.Fatal(err)
	}
	release, err := primary.CreateRelease(ctx, model.CreateRelease{ProjectID: project.ID, Name: "Planned"})
	if err != nil {
		t.Fatal(err)
	}

	adapter := releaseAdmissionStore{primary, make(chan struct{}), make(chan struct{})}
	svc := service.NewTaskService(service.DepsFromFullStore(adapter))
	create := model.CreateTask{ProjectID: project.ID, ReleaseID: release.ID, Title: "Before activation"}
	membership := make(chan error, 1)
	go func() {
		_, err := svc.Create(ctx, create)
		membership <- err
	}()
	select {
	case <-adapter.read:
	case err := <-membership:
		t.Fatalf("create returned before reading release: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	db := rival.(*sqlite.SQLiteStore).DB()
	if _, err := db.ExecContext(ctx, "PRAGMA busy_timeout=1"); err != nil {
		t.Fatal(err)
	}
	active := "in_progress"
	_, rivalErr := rival.UpdateRelease(ctx, release.ID, model.UpdateRelease{Status: &active})
	close(adapter.resume)
	if rivalErr == nil || !strings.Contains(rivalErr.Error(), "SQLITE_BUSY") {
		t.Fatalf("rival activated between release observation and admission: %v", rivalErr)
	}
	if err := <-membership; err != nil {
		t.Fatalf("planned membership = %v", err)
	}
	if _, err := rival.UpdateRelease(ctx, release.ID, model.UpdateRelease{Status: &active}); err != nil {
		t.Fatal(err)
	}
	svc = service.NewTaskService(service.DepsFromFullStore(primary))
	create.Title = "After activation"
	_, err = svc.Create(ctx, create)
	var refused *taskpolicy.ReleaseAdditionError
	if !errors.As(err, &refused) || refused.Kind != taskpolicy.ReleaseAdditionRequired {
		t.Fatalf("unapproved membership after activation = %v", err)
	}
	rows, err := primary.ListTasks(ctx, storage.TaskFilter{ReleaseID: release.ID})
	if err != nil || len(rows) != 1 || rows[0].Title != "Before activation" {
		t.Fatalf("release members = %+v, %v", rows, err)
	}
}
