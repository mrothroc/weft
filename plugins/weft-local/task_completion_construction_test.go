package weftlocal

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
)

func TestCompletionConstructionUsesPluginRoot(t *testing.T) {
	for _, kind := range []string{"injected", "lazy"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			if err := os.MkdirAll(filepath.Join(root, ".weft"), 0755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(root, ".weft/process.yaml"), []byte(completionProcessYAML("delivery", "delivered")), 0600); err != nil {
				t.Fatal(err)
			}
			opts := []Option{WithProjectRoot(root)}
			// The injected store was opened for a different root. The plugin's
			// operator root must govern completion in every service built over it.
			if kind == "injected" {
				opts = append(opts, WithStore(b4HandlerStore(t)))
			}
			p, err := New(initializeLazyStoreRoot(t, root), opts...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = p.Close() })
			store := p.Store()
			project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "root binding"})
			if err != nil {
				t.Fatal(err)
			}
			for _, transaction := range []bool{false, true} {
				svc := service.NewTaskService(service.DepsFromFullStore(store))
				task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "completion"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = svc.Claim(t.Context(), task.ID, "owner"); err != nil {
					t.Fatal(err)
				}
				establishProcessCompletionEvidence(t, p, store, task.ID)
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				complete := func(bound *service.TaskService) error {
					got, err := bound.Complete(ctx, task.ID, "owner", "done")
					if err != nil {
						return err
					}
					if got.Status != "delivered" {
						t.Fatalf("store-derived service used %q instead of plugin workflow delivered", got.Status)
					}
					return nil
				}
				if transaction {
					err = store.WithTx(ctx, func(tx storage.Store) error {
						return complete(service.NewTaskService(service.DepsFromFullStore(tx)).InTransaction(tx))
					})
				} else {
					err = complete(svc)
				}
				cancel()
				if err != nil {
					t.Fatalf("store-derived service lost plugin root: %v", err)
				}
			}
		})
	}
}
