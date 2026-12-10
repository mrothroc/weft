package dispatch_test

import (
	"errors"
	"strings"
	"testing"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/executor"
)

func preflightRegistry(t *testing.T, inventory []string, extra ...string) *executor.ExecutorRegistry {
	t.Helper()
	r := executor.NewExecutorRegistry()
	r.RegisterAdapter("test", func(executor.ExecutorConfig) (executor.Executor, error) { return nil, nil })
	configs := []executor.ExecutorConfig{{Name: "sole", Adapter: "test"}, {Name: "alias", Adapter: "test"}}
	for _, name := range extra {
		configs = append(configs, executor.ExecutorConfig{Name: name, Adapter: "test"})
	}
	if err := r.LoadFromConfig(configs); err != nil {
		t.Fatal(err)
	}
	if err := r.SetInventoryNames(inventory); err != nil {
		t.Fatal(err)
	}
	return r
}

func TestLocalEnginePreflightWithoutValidator(t *testing.T) {
	for _, tc := range []struct {
		name            string
		inventory       []string
		requested, want string
	}{
		{"unknown", []string{"sole"}, "missing", "STAGE_ENGINE_UNAVAILABLE"},
		{"explicit-alias", []string{"sole"}, "alias", ""},
		{"default", []string{"sole"}, "", ""},
		{"empty", nil, "", "EXECUTOR_REQUIRED"},
		{"ambiguous", []string{"sole", "alias"}, "", "EXECUTOR_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &collaborators{}
			r := preflightRegistry(t, tc.inventory)
			svc := dispatch.NewService(dispatch.Deps{ProjectRoot: t.TempDir(), Registry: r, LocalEnqueuer: c, TaskCreator: poolExecutionTaskCreator{c}, WorkSessionBeginner: c})
			p, err := svc.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", ProjectID: "project", Executor: tc.requested}, dispatch.ConfigSnapshot{})
			if p != nil {
				defer p.FinalizeSession(t.Context())
			}
			if tc.want != "" {
				var unavailable *coreexec.EngineUnavailableError
				var required *coreexec.ExecutorRequiredError
				if err == nil || (tc.want == "STAGE_ENGINE_UNAVAILABLE" && !errors.As(err, &unavailable)) || (tc.want == "EXECUTOR_REQUIRED" && !errors.As(err, &required)) {
					t.Errorf("want %s refusal, got %v", tc.want, err)
				}
				if len(c.effects) != 0 {
					t.Errorf("refusal created durable effects: %v", c.effects)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			out, err := p.Submit(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			want := tc.requested
			if want == "" {
				want = "sole"
			}
			if out.Executor != want || len(c.requests) != 1 || c.requests[0].RequiredEngine != want {
				t.Fatalf("resolved engine not propagated: %+v requests=%+v", out, c.requests)
			}
		})
	}
}

func TestLocalEngineResolutionOrder(t *testing.T) {
	for _, tc := range []struct {
		name, requested, model, want string
		inventory                    []string
	}{
		{"explicit-before-model", "missing", "sole", "unknown local executor", nil},
		{"omitted-model-hint", "", "sole", "looks like an engine name", []string{"sole"}},
		{"omitted-error-after-model", "", "sole", "looks like an engine name", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &collaborators{}
			svc := dispatch.NewService(dispatch.Deps{ProjectRoot: t.TempDir(), Registry: preflightRegistry(t, tc.inventory), LocalEnqueuer: c})
			_, err := svc.PrepareEnqueue(t.Context(), dispatch.EnqueueInput{Prompt: "fixture", Executor: tc.requested, Model: tc.model}, dispatch.ConfigSnapshot{})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal precedence: %v, want %s", err, tc.want)
			}
		})
	}
}
