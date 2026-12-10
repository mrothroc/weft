package mcp_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/process"
)

func TestHandleEnqueue_ActiveProjectWorkflow(t *testing.T) {
	root := t.TempDir()
	resolver, err := process.NewProcessResolver(context.Background(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, ".weft", "process.yaml")
	data := "# preserved YAML\nprocess: {name: availability}\ninitial: working\nstates:\n - {name: working, executor_action: execute}\n - {name: checked, terminal: true, terminal_kind: success}\ntransitions:\n - {from: working, to: [checked]}\n"
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"implicit", "matching", "collision", "force", "invalid"} {
		t.Run(mode, func(t *testing.T) {
			reg := newTestRegistry(t, []executor.ExecutorConfig{{Name: "test-exec", Adapter: "test", MaxConcurrent: 1}})
			enqueuer := &mockEnqueuer{}
			lifecycle := &recordingLifecycle{mockLifecycle: mockLifecycle{processName: "default"}}
			deps := mcp.DispatchDeps{Hydrator: &mockHydrator{}, Lifecycle: lifecycle}
			tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: t.TempDir(), Enqueuer: enqueuer, LocalEnqueuer: enqueuer, DispatchDeps: &deps, ProcessResolver: resolver, PrerequisitePolicy: allowPrerequisitePolicy})
			args := map[string]any{"action": "enqueue", "task_id": "active-file-task", "executor": "test-exec"}
			switch mode {
			case "matching":
				args["workflow"] = "availability"
			case "collision":
				args["workflow"] = "default"
			case "force":
				args["force"] = true
			case "invalid":
				if err := os.WriteFile(path, []byte("process: ["), 0600); err != nil {
					t.Fatal(err)
				}
			}
			result := callDaemonTool(t, tool, args)
			text := daemonResultText(t, result)
			if lifecycle.invoked {
				t.Fatal("active file must take precedence over project process_name")
			}
			if mode == "collision" || mode == "invalid" {
				if !result.IsError {
					t.Fatalf("expected refusal, got %s", text)
				}
				if !strings.Contains(text, path) {
					t.Errorf("error %s missing %s", text, path)
				}
				if mode == "collision" {
					for _, want := range []string{"default", "availability", "omit --workflow"} {
						if !strings.Contains(text, want) {
							t.Errorf("collision %s missing %s", text, want)
						}
					}
				}
				if enqueuer.lastReq.TaskID != "" {
					t.Fatal("refused workflow was enqueued")
				}
				return
			}
			if result.IsError {
				t.Fatal(text)
			}
			var response struct{ Hint string }
			if err := json.Unmarshal([]byte(text), &response); err != nil {
				t.Fatal(err)
			}
			wf := enqueuer.lastReq.Workflow
			if wf == nil || wf.ProcessName != "availability" || wf.ProcessYAML != data || response.Hint != "" {
				t.Fatalf("workflow=%+v response=%s", wf, text)
			}
		})
	}
}
