package dispatch

import (
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestDefaultExecutorAdhoc(t *testing.T) {
	registry := reviewRegistry(t)
	if err := registry.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "pi", Adapter: "fixture", MaxConcurrent: 1}}); err != nil {
		t.Fatal(err)
	}
	var cfg ConfigSnapshot
	if err := json.Unmarshal([]byte(`{"DefaultExecutor":"pi"}`), &cfg); err != nil {
		t.Fatal(err)
	}
	s := NewService(Deps{ProjectRoot: reviewRoot(t), Registry: registry, Adhoc: &AdhocDeps{RuntimeInputs: runtimepath.Capture(),
		Capabilities: reviewCapabilities{}, EngineFactory: func(string) (executor.RuntimeEngine, error) {
			t.Fatal("preparation must not create an engine")
			return nil, nil
		},
	}})
	p, err := s.PrepareDispatch(t.Context(), DispatchInput{Placement: "adhoc", EnqueueInput: EnqueueInput{Prompt: "fixture"}}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.FinalizeSession(t.Context())
	if p.input.Executor != "pi" {
		t.Fatalf("prepared engine = %q, want pi", p.input.Executor)
	}
}

func TestDefaultExecutorSnapshotJSON(t *testing.T) {
	for _, tc := range []struct {
		name, input, want string
	}{
		{"legacy", `{}`, `{"AllowCrossDirectory":true,"ExecutionTimeout":60000000000}`},
		{"defaults", `{"ExecutorDefaults":{}}`, `{"AllowCrossDirectory":true,"ExecutionTimeout":60000000000}`},
		{"populated", `{"ExecutorDefaults":{"pi":{"adapter":"pi"}}}`, ""},
		{"preference", `{"DefaultExecutor":"pi"}`, `{"DefaultExecutor":"pi","AllowCrossDirectory":true,"ExecutionTimeout":60000000000}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cfg ConfigSnapshot
			if err := json.Unmarshal([]byte(tc.input), &cfg); err != nil {
				t.Fatal(err)
			}
			cfg.AllowCrossDirectory, cfg.ExecutionTimeout = true, time.Minute
			got, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			want := tc.want
			if want == "" {
				// Reproduce the pre-key struct encoding, including field order.
				legacy := struct {
					ExecutorDefaults    executor.ExecutionSettingsSnapshot `json:",omitempty"`
					AllowCrossDirectory bool
					ExecutionTimeout    time.Duration
				}{cfg.ExecutorDefaults, true, time.Minute}
				data, marshalErr := json.Marshal(legacy)
				if marshalErr != nil {
					t.Fatal(marshalErr)
				}
				want = string(data)
			}
			if string(got) != want {
				t.Fatalf("snapshot JSON = %s, want exact bytes %s", got, want)
			}
		})
	}
}
