//go:build unix

package capstones

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// Assembled bundled-worker proof with a deliberately model-omitting proxy.
// The composed dispatch test separately proves the remote omitted-executor
// admission. Neither fixture claims to execute a live remote fleet.
func asStageModelReceivedLease(t *testing.T, binary string) {
	for _, omit := range []bool{true, false} {
		name := "passthrough_control"
		if omit {
			name = "provider_omits_model"
		}
		t.Run(name, func(t *testing.T) {
			f := asProgressFixture(t, binary)
			workflow := strings.Replace(asProgressWorkflow, "executor_action: implement}", "executor_action: implement, execution: {}}", 1)
			if err := os.WriteFile(filepath.Join(f.cli.Root, ".weft", "workflows", "default.yaml"), []byte(workflow), 0600); err != nil {
				t.Fatal(err)
			}
			// The shared fake composes e2eutil.NativeCodexStream. An
			// `execution: {}` stage runs a codex native session with --json, so the
			// fake already emits the native event stream and the positive control
			// needs no private patch. The launch witness stays in the shared fake.
			shadow := asInstallShadowPlugin(t, f, "passthrough")
			real := filepath.Join(shadow, "bin", "weft-local.real")
			// Build the provider worker from this source, never an old staged payload.
			// It is private fixture output; the tracked bundled tree remains untouched.
			build := exec.Command("go", "build", "-o", real, "./cmd/weft-local")
			build.Dir = e2eutil.FindRepoRoot()
			if out, err := build.CombinedOutput(); err != nil {
				t.Fatalf("build fixture provider: %v\n%s", err, out)
			}
			witness := filepath.Join(t.TempDir(), "lease-witness")
			flag := "false"
			if omit {
				flag = "true"
			}
			build = exec.Command("go", "build", "-ldflags", "-X main.realBinary="+real+" -X main.omitModel="+flag+" -X main.witness="+witness, "-o", filepath.Join(shadow, "bin", "weft-local"), "./test/e2e/testdata/model-lease-proxy")
			build.Dir = e2eutil.FindRepoRoot()
			if out, err := build.CombinedOutput(); err != nil {
				t.Fatalf("build lease proxy: %v\n%s", err, out)
			}
			asAssertShadowProvider(t, f)
			project := f.cli.Project(t)
			task := f.cli.Task(t, project, "received staged model fixture")
			result := f.enqueue(t, map[string]any{"task_id": task, "model": "resolved-model"})
			if result.IsError {
				t.Fatalf("resolved dispatch refused: %+v", result)
			}
			f.releaseEngine(t)
			f.startWorker(t)
			f.waitQueueTerminal(t, task, 60*time.Second)
			f.workerStop()
			if data, err := os.ReadFile(witness); err != nil {
				t.Fatalf("proxy missed received lease: %v", err)
			} else {
				t.Logf("fixture witness: %s", data)
			}
			if !omit {
				if f.taskStatus(t, task) != "completed" || !asHasLine(f.execLines(t), "start "+task) {
					t.Fatalf("positive control failed: status=%s lines=%v", f.taskStatus(t, task), f.execLines(t))
				}
				return
			}
			if f.taskStatus(t, task) != "blocked" || f.queueStatus(t, task) != "failed" || f.claim(t, task) != "" {
				t.Errorf("received invalid lease not settled: task=%s queue=%s claim=%q", f.taskStatus(t, task), f.queueStatus(t, task), f.claim(t, task))
			}
			blocked := f.blockedTransitions(t, task)
			if len(blocked) != 1 || !strings.HasPrefix(blocked[0].Reason, `STAGE_MODEL_REQUIRED: stage "in_progress"`) {
				t.Errorf("not one typed failure: %+v", blocked)
			}
			if lines := f.execLines(t); len(lines) != 0 {
				t.Errorf("native engine started: %v", lines)
			}
			if paths, _ := filepath.Glob(filepath.Join(f.cli.Root, ".weft", "run-sessions", "*")); len(paths) != 0 {
				t.Errorf("native session directories: %v", paths)
			}
			if paths, _ := filepath.Glob(filepath.Join(e2eutil.WorkerRuntime(t, f.cli.Root, f.cli.Env).Workspaces(), "*")); len(paths) != 0 {
				t.Errorf("workspace allocation remains: %v", paths)
			}
		})
	}
}
