//go:build unix

package dispatch_test

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

// TestRemoteQueueRequiresExecutorBeforeEffects proves that a remote-queue
// dispatch with no executor and no configured default is refused at
// preparation with a typed EXECUTOR_REQUIRED refusal, before the provider is
// called and before any journal, task-creation or work-session effect.
func TestRemoteQueueRequiresExecutorBeforeEffects(t *testing.T) {
	t.Run("no-default-refuses", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		registry := preflightRegistry(t, []string{"alpha", "beta"}, "alpha", "beta")
		c := &collaborators{}
		service := dispatch.NewService(dispatch.Deps{
			ProjectRoot:         root,
			Registry:            registry,
			Enqueuer:            capablePoolEnqueuer{c},
			WorkSessionBeginner: c,
			TaskCreator:         poolExecutionTaskCreator{c},
		})
		p, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project"}, dispatch.ConfigSnapshot{})
		if p != nil {
			defer p.FinalizeSession(t.Context())
		}
		var required *executor.ExecutorRequiredError
		if !errors.As(err, &required) {
			t.Fatalf("want typed ExecutorRequiredError, got %v", err)
		}
		offered := slices.Clone(required.Available)
		slices.Sort(offered)
		if !reflect.DeepEqual(offered, []string{"alpha", "beta"}) {
			t.Fatalf("offered executors = %v, want [alpha beta]", required.Available)
		}
		if !strings.Contains(err.Error(), "remote") {
			t.Fatalf("refusal does not name the remote queue: %v", err)
		}
		if p != nil {
			t.Fatalf("refusal returned a prepared attempt: %+v", p)
		}
		if len(c.requests) != 0 {
			t.Fatalf("remote enqueuer received a request: %+v", c.requests)
		}
		for _, effect := range c.effects {
			if effect == "create" || effect == "begin" {
				t.Fatalf("refusal ran a %q effect: %v", effect, c.effects)
			}
		}
		assertNoDispatchAdmissions(t, root)
	})

	t.Run("default-resolves", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		registry := preflightRegistry(t, []string{"alpha"}, "alpha")
		c := &collaborators{}
		service := dispatch.NewService(dispatch.Deps{
			ProjectRoot:         root,
			Registry:            registry,
			Enqueuer:            capablePoolEnqueuer{c},
			WorkSessionBeginner: c,
			TaskCreator:         poolExecutionTaskCreator{c},
		})
		p, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project"}, dispatch.ConfigSnapshot{DefaultExecutor: "alpha"})
		if err != nil {
			t.Fatalf("remote default was refused: %v", err)
		}
		defer p.FinalizeSession(t.Context())
		if _, err := p.Submit(t.Context()); err != nil {
			t.Fatalf("submit with resolved default: %v", err)
		}
		if len(c.requests) != 1 || c.requests[0].RequiredEngine != "alpha" {
			t.Fatalf("default did not reach the enqueuer: %+v", c.requests)
		}
	})

	t.Run("model-hint-precedes-refusal", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		// No default and an empty inventory: the deferred EXECUTOR_REQUIRED
		// refusal must not pre-empt the model=engine-name hint that the local
		// omission path also emits after model validation.
		registry := preflightRegistry(t, []string{}, "fixture")
		c := &collaborators{}
		service := dispatch.NewService(dispatch.Deps{
			ProjectRoot:         root,
			Registry:            registry,
			Enqueuer:            capablePoolEnqueuer{c},
			WorkSessionBeginner: c,
			TaskCreator:         poolExecutionTaskCreator{c},
		})
		p, err := service.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Model: "fixture"}, dispatch.ConfigSnapshot{})
		if p != nil {
			defer p.FinalizeSession(t.Context())
		}
		if err == nil || !strings.Contains(err.Error(), `did you mean executor="fixture"`) {
			t.Fatalf("remote omission pre-empted the model/engine hint: %v", err)
		}
		var required *executor.ExecutorRequiredError
		if errors.As(err, &required) {
			t.Fatalf("model hint arrived after the executor refusal: %v", err)
		}
		if len(c.requests) != 0 {
			t.Fatalf("hint case reached the enqueuer: %+v", c.requests)
		}
		assertNoDispatchAdmissions(t, root)
	})
}

// assertNoDispatchAdmissions accepts either a never-created daemon.db or a
// store with no enqueue admission row.
func assertNoDispatchAdmissions(t *testing.T, root string) {
	t.Helper()
	dbPath := filepath.Join(root, ".weft", "daemon.db")
	if _, err := os.Stat(dbPath); errors.Is(err, os.ErrNotExist) {
		return
	}
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Errorf("close dispatch admissions store: %v", err)
		}
	})
	var count int
	if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM dispatch_admissions").Scan(&count); err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return
		}
		t.Fatalf("inspect dispatch_admissions: %v", err)
	}
	if count != 0 {
		t.Fatalf("refusal left %d dispatch_admissions rows", count)
	}
}
