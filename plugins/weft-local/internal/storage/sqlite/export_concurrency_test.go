package sqlite

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestGenericMirrorUsesRegisteredTable(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	s, err := New(filepath.Join(root, "store.db"), root, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	entities := NewEntityStore(s.db, s)
	const entity = "agents"
	if err := entities.EnsureEntity(ctx, entity, nil); err != nil {
		t.Fatal(err)
	}
	id, err := entities.CreateEntity(ctx, entity, map[string]any{"label": "initial"})
	if err != nil {
		t.Fatal(err)
	}
	if err := entities.UpdateEntity(ctx, entity, id, map[string]any{"label": "current"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".weft", entity, id+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var mirror map[string]any
	if err := json.Unmarshal(data, &mirror); err != nil {
		t.Fatal(err)
	}
	if mirror["label"] != "current" {
		t.Fatalf("generic mirror = %s", data)
	}
	if err := entities.DeleteEntity(ctx, entity, id); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("generic mirror remains after deletion: %v", err)
	}
}

func TestMirrorSkipsSupersededCommit(t *testing.T) {
	for _, deleting := range []bool{false, true} {
		name := "newer update"
		if deleting {
			name = "newer delete"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			s, err := New(filepath.Join(root, "store.db"), root, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = s.Close() })
			project, err := s.CreateProject(ctx, model.CreateProject{Name: "mirror ordering"})
			if err != nil {
				t.Fatal(err)
			}
			task, err := s.CreateTask(ctx, model.CreateTask{ProjectID: project.ID, Title: "initial"})
			if err != nil {
				t.Fatal(err)
			}

			committed := make(chan struct{})
			publish := make(chan struct{})
			done := make(chan error, 1)
			t.Cleanup(func() {
				close(publish)
				select {
				case <-done:
				case <-time.After(5 * time.Second):
					t.Error("first transaction did not finish")
				}
			})
			go func() {
				defer close(done)
				done <- s.WithTx(ctx, func(tx storage.Store) error {
					if !AfterCommit(tx, func() {
						close(committed)
						<-publish
					}) {
						return errors.New("missing post-commit barrier")
					}
					title := "older"
					_, err := tx.UpdateTask(ctx, task.ID, model.UpdateTaskData{Title: &title, ExpectedUpdatedAt: &task.UpdatedAt})
					return err
				})
			}()
			select {
			case <-committed:
			case err := <-done:
				t.Fatalf("old mutation did not reach commit barrier: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("old mutation did not commit")
			}
			if deleting {
				err = s.DeleteTask(ctx, task.ID)
			} else {
				current, getErr := s.GetTask(ctx, task.ID)
				if getErr != nil {
					t.Fatal(getErr)
				}
				title := "newer"
				_, err = s.UpdateTask(ctx, task.ID, model.UpdateTaskData{Title: &title, ExpectedUpdatedAt: &current.UpdatedAt})
			}
			if err != nil {
				t.Fatal(err)
			}
			publish <- struct{}{}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(root, ".weft", "tasks", task.ID+".json"))
			if deleting {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("old callback resurrected deleted mirror: %v %s", err, data)
				}
				return
			}
			var mirror model.Task
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(data, &mirror); err != nil {
				t.Fatal(err)
			}
			if mirror.Title != "newer" {
				t.Fatalf("mirror title = %q after newer commit, want newer", mirror.Title)
			}
		})
	}
}
