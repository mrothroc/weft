package executor

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
)

func TestCreateForExecutionRetainsEnvAllowlist(t *testing.T) {
	registry := NewExecutorRegistry()
	var current ExecutorConfig
	registry.RegisterAdapter("fixture", func(cfg ExecutorConfig) (Executor, error) {
		current = cfg
		return NewMockExecutor(), nil
	})
	extra := []string{"FIXTURE_TRUSTED"}
	empty := ExecutorConfig{Adapter: "fixture", Name: "empty", MaxConcurrent: 1}
	explicit := ExecutorConfig{Adapter: "fixture", Name: "explicit", MaxConcurrent: 1}
	empty.EnvAllowlist = []string{}
	explicit.EnvAllowlist = extra
	if err := registry.LoadFromConfig([]ExecutorConfig{empty, explicit}); err != nil {
		t.Fatal(err)
	}
	extra[0] = "FIXTURE_CHANGED"
	for _, tc := range []struct {
		name string
		want []string
	}{{"empty", []string{}}, {"explicit", []string{"FIXTURE_TRUSTED"}}} {
		t.Run(tc.name, func(t *testing.T) {
			stage := coreexecutor.StageExecution{Engine: tc.name, Adapter: "fixture",
				Options: map[string]string{"env_allowlist": "WEFT_STAGE_CANARY"}}
			if _, err := registry.CreateForExecution(tc.name, stage); err != nil {
				t.Fatal(err)
			}
			got := current.EnvAllowlist
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("stage widened the profile or lost its empty state: %q want %q", got, tc.want)
			}
			if len(got) > 0 {
				got[0] = "FIXTURE_FACTORY_CHANGED"
			}
			if _, err := registry.Create(tc.name, ""); err != nil {
				t.Fatal(err)
			}
			again := current.EnvAllowlist
			if !reflect.DeepEqual(again, tc.want) {
				t.Fatalf("later invocation inherited a mutated recipe: %q", again)
			}
		})
	}
	frozen, err := json.Marshal(registry.ExecutionDefaults())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(frozen), "FIXTURE_TRUSTED") {
		t.Error("frozen settings expose the operator's profile")
	}
}
