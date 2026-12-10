package mcp_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

func TestEnqueueDefaultExecutor(t *testing.T) {
	for _, tc := range []struct {
		name, preference, explicit, want, refusal string
		inventory                                 []string
		registered                                []string
	}{
		{"two", "pi", "", "pi", "", []string{"other", "pi"}, []string{"other", "pi"}},
		{"one-inventory", "pi", "", "pi", "", []string{"other"}, []string{"other", "pi"}},
		{"zero-inventory", "pi", "", "pi", "", []string{}, []string{"other", "pi"}},
		{"explicit", "pi", "other", "other", "", []string{"other", "pi"}, []string{"other", "pi"}},
		{"unavailable", "pi", "", "", "STAGE_ENGINE_UNAVAILABLE", []string{"other"}, []string{"other"}},
		{"unavailable-zero", "pi", "", "", "STAGE_ENGINE_UNAVAILABLE", []string{}, nil},
		{"ambiguous", "", "", "", "EXECUTOR_REQUIRED", []string{"other", "pi"}, []string{"other", "pi"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var configs []executor.ExecutorConfig
			for _, name := range tc.registered {
				configs = append(configs, executor.ExecutorConfig{Name: name, Adapter: "test"})
			}
			reg := newTestRegistry(t, configs)
			if err := reg.SetInventoryNames(tc.inventory); err != nil {
				t.Fatal(err)
			}
			root := writeDaemonYAML(t, "executors: [{name: other, adapter: pi, max_concurrent: 1}, {name: pi, adapter: pi, max_concurrent: 1}]\ndefault_executor: '"+tc.preference+"'\n")
			cfg, err := daemon.LoadConfig(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := cfg.Validate(); err != nil {
				t.Fatal(err)
			}
			snapshot := mcp.DispatchConfigSnapshot{DefaultExecutor: cfg.DefaultExecutor, ExecutorDefaults: cfg.ExecutionDefaults()}
			creator, beginner := newTestTaskCreator(), &sessionFakeBeginner{}
			tool, queue := newQueueBackedDaemonToolWithDeps(t, reg, mcp.DaemonToolDeps{
				ProjectRoot: root, TaskCreator: creator, WorkSessionBeginner: beginner,
				DispatchConfigSource: func() (mcp.DispatchConfigSnapshot, error) { return snapshot, nil },
			})
			result := callDaemonTool(t, tool, map[string]any{"action": "enqueue", "prompt": "fixture", "project_id": "project", "executor": tc.explicit})
			text := daemonResultText(t, result)
			if tc.refusal != "" {
				if !result.IsError || !strings.Contains(text, tc.refusal) || !strings.Contains(text, "pi") {
					t.Fatalf("refusal = %s, want %s naming pi", text, tc.refusal)
				}
				if tc.name == "ambiguous" && text != "EXECUTOR_REQUIRED: local enqueue requires an executor: required engine is empty; available executors: other, pi" {
					t.Fatalf("ambiguity = %s", text)
				}
				if queue.Count() != 0 || creator.counter.Load() != 0 || beginner.beginCalls.Load() != 0 {
					t.Fatal("refusal caused durable effects")
				}
				if tc.preference != "" {
					if _, err := os.Stat(filepath.Join(root, ".weft", "daemon.db")); !os.IsNotExist(err) {
						t.Fatalf("unavailable default created an admission journal: %v", err)
					}
				}
				return
			}
			if result.IsError {
				t.Fatalf("enqueue refused: %s", text)
			}
			if queue.Count() != 1 || queue.specs[0].RequiredEngine != tc.want {
				t.Fatalf("queue = %+v, want engine %s", queue.specs, tc.want)
			}
			var response struct {
				Executor string `json:"executor"`
			}
			if err := json.Unmarshal([]byte(text), &response); err != nil {
				t.Fatal(err)
			}
			if response.Executor != tc.want {
				t.Fatalf("response engine = %s, want %s", response.Executor, tc.want)
			}
		})
	}
}
