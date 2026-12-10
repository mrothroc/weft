package service

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/model"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	pluginsqlite "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
)

func TestCompletionConstructionUsesStoreWorkflow(t *testing.T) {
	for _, mode := range []string{"direct", "transaction", "rebound"} {
		for _, tier := range []string{"bundled", "tier1", "tier2", "both", "malformed"} {
			t.Run(mode+"/"+tier, func(t *testing.T) {
				root := t.TempDir()
				write := func(path, target string) {
					t.Helper()
					path = filepath.Join(root, path)
					if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
						t.Fatal(err)
					}
					data := "process: {name: delivery}\ninitial: todo\nstates:\n - {name: todo, claimable: true, claim_target: claimed}\n - {name: claimed}\n - {name: in_progress, executor_action: implement}\n - {name: " + target + ", terminal: true, terminal_kind: success}\ntransitions:\n - {from: todo, to: [claimed]}\n - {from: claimed, to: [in_progress]}\n - {from: in_progress, to: [" + target + "]}\n"
					if target == "broken" {
						data = "invalid: ["
					}
					if err := os.WriteFile(path, []byte(data), 0600); err != nil {
						t.Fatal(err)
					}
				}
				want := "completed"
				if tier == "tier2" || tier == "both" || tier == "malformed" {
					write(".weft/workflows/default.yaml", "shipped")
					want = "shipped"
				}
				if tier == "tier1" || tier == "both" {
					write(".weft/process.yaml", "delivered")
					want = "delivered"
				}
				store, err := pluginsqlite.New(filepath.Join(root, ".weft/sdlc.db"), root, false)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = store.Close() })
				project, err := store.CreateProject(t.Context(), model.CreateProject{Name: "construction"})
				if err != nil {
					t.Fatal(err)
				}
				svc := NewTaskService(DepsFromFullStore(store))
				task, err := svc.Create(t.Context(), model.CreateTask{ProjectID: project.ID, Title: "completion"})
				if err != nil {
					t.Fatal(err)
				}
				if _, err = svc.Claim(t.Context(), task.ID, "owner"); err != nil {
					t.Fatal(err)
				}
				if tier == "malformed" {
					write(".weft/process.yaml", "broken")
				} else {
					enterCheckedWorkForTest(t, svc, task.ID)
				}

				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				complete := func(bound *TaskService) error {
					got, err := bound.Complete(ctx, task.ID, "owner", "done")
					if tier == "malformed" {
						if err == nil || !strings.Contains(err.Error(), "process.yaml") {
							t.Fatalf("unreadable tier1 workflow failure=%v", err)
						}
						current, getErr := bound.Get(ctx, task.ID)
						if getErr != nil || current.Status != model.TaskStatusClaimed {
							t.Fatalf("refusal changed task: %+v %v", current, getErr)
						}
						return nil
					}
					if err != nil {
						t.Fatalf("constructor omitted active completion lookup: %v", err)
					}
					if string(got.Status) != want {
						t.Fatalf("completion status=%q want %q from active workflow", got.Status, want)
					}
					return nil
				}
				if mode == "direct" {
					err = complete(svc)
				} else {
					err = store.WithTx(ctx, func(tx storage.Store) error {
						bound := NewTaskService(DepsFromFullStore(tx))
						if mode == "rebound" {
							bound = svc.InTransaction(tx)
						}
						return complete(bound)
					})
				}
				if err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestCompletionConstructionUnknownRootRefuses(t *testing.T) {
	_, store := newPluginTestTaskService(t)
	deps := DepsFromFullStore(store)
	// A decorator that erases workflow-root metadata cannot silently select the
	// embedded workflow. Local SQLite and lazy stores expose the root explicitly.
	deps.CRUD.Store = struct{ storage.TaskStore }{store}
	svc := NewTaskService(deps)
	if svc.completionDefinitions == nil {
		t.Fatal("constructor omitted completion lookup")
	}
	check := func(bound *TaskService) error {
		_, err := bound.completionDefinition(t.Context(), &model.Task{})
		if err == nil || !strings.Contains(err.Error(), "workflow root unavailable") {
			t.Fatalf("unknown workflow root became embedded default: %v", err)
		}
		return nil
	}
	_ = check(svc)
	if err := store.WithTx(t.Context(), func(tx storage.Store) error { return check(svc.InTransaction(tx)) }); err != nil {
		t.Fatal(err)
	}
}
