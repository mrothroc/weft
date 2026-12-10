//go:build unix

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type workflowRefusalLifecycle struct{ cliRangePolicy }

func (workflowRefusalLifecycle) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "", nil
}

type workflowRefusalQueue struct{ dispatch.TaskEnqueuer }

func (workflowRefusalQueue) ValidateRunContract(context.Context) error       { return nil }
func (workflowRefusalQueue) ValidateLifecycleContract(context.Context) error { return nil }

func TestTasksDispatchWorkflowRequiredExit(t *testing.T) {
	const childEnv = "WEFT_WORKFLOW_REQUIRED_EXIT_CHILD"
	if placement := os.Getenv(childEnv); placement != "" {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		reg := iexecutor.NewExecutorRegistry()
		tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{
			ProjectRoot: root, Enqueuer: workflowRefusalQueue{},
			DispatchDeps: &mcp.DispatchDeps{Lifecycle: workflowRefusalLifecycle{}, Hydrator: iexecutor.NewMapHydrator()},
			PrerequisitePolicy: func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
				return dispatch.PrerequisiteResult{MayBegin: true}, nil
			},
			Adhoc: &dispatch.AdhocDeps{
				RuntimeInputs: runtimepath.Capture(),
				Capabilities:  runcomposition.Capabilities{Gates: &cliRangeGates{}, Prompts: worker.DefaultPromptContextExtractor()},
				TaskOwner:     "fixture",
				TaskCall: func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
					return nil, errors.New("unexpected coordination before workflow refusal")
				},
				EngineFactory: func(string) (executor.RuntimeEngine, error) {
					return nil, errors.New("unexpected engine before workflow refusal")
				},
			},
		})
		reg.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return iexecutor.NewMockExecutor(), nil })
		if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
			t.Fatal(err)
		}
		tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return tool, nil }
		cmd := newTasksDispatchCommand()
		cmd.SetArgs([]string{"task", "--placement", placement, "--executor", "fixture", "--root", root, "--force"})
		if err := cmd.Execute(); err != nil {
			exitCommandError(err)
		}
		t.Fatal("expected refusal")
	}

	const wantStderr = "Error: dispatch_workflow_required: Supply --workflow <name> or configure the task project's process_name or active project workflow file, then dispatch again.\n"
	for _, placement := range []string{"pool", "adhoc"} {
		t.Run(placement, func(t *testing.T) {
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestTasksDispatchWorkflowRequiredExit$")
			cmd.Env = append(os.Environ(), childEnv+"="+placement)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			err = cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 || stderr.String() != wantStderr {
				t.Fatalf("want exit 2 and stderr %q; got %v stdout=%q stderr=%q", wantStderr, err, &stdout, &stderr)
			}
			wantStdout := ""
			if placement == "adhoc" {
				wantStdout = `outcome=refused exit_code=2 run="" placement=adhoc provider_terminal=none report_kind=""` +
					` error_kind="dispatch_workflow_required" cause="The stored task has no resolved workflow."` +
					` next_step="Supply --workflow <name> or configure the task project's process_name or active project workflow file, then dispatch again."` +
					` message="dispatch_workflow_required: Supply --workflow <name> or configure the task project's process_name or active project workflow file, then dispatch again."` + "\n"
			}
			if stdout.String() != wantStdout {
				t.Fatalf("stdout=%q, want %q", &stdout, wantStdout)
			}
		})
	}
}

// TestTasksDispatchReportsInvalidProjectWorkflow pins that the CLI's first line
// for a broken .weft/process.yaml is the file's parse error with its path and
// line, not the "Supply --workflow" remedy reserved for absence.
func TestTasksDispatchReportsInvalidProjectWorkflow(t *testing.T) {
	const placementEnv, rootEnv = "WEFT_INVALID_WORKFLOW_PLACEMENT", "WEFT_INVALID_WORKFLOW_ROOT"
	if placement := os.Getenv(placementEnv); placement != "" {
		root := os.Getenv(rootEnv)
		reg := iexecutor.NewExecutorRegistry()
		reg.RegisterAdapter("fixture", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) { return iexecutor.NewMockExecutor(), nil })
		if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "fixture", Adapter: "fixture"}}); err != nil {
			t.Fatal(err)
		}
		tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{
			ProjectRoot: root, Enqueuer: workflowRefusalQueue{},
			DispatchDeps: &mcp.DispatchDeps{Lifecycle: workflowRefusalLifecycle{}, Hydrator: iexecutor.NewMapHydrator()},
			PrerequisitePolicy: func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
				return dispatch.PrerequisiteResult{MayBegin: true}, nil
			},
			Adhoc: &dispatch.AdhocDeps{
				RuntimeInputs: runtimepath.Capture(),
				Capabilities:  runcomposition.Capabilities{Gates: &cliRangeGates{}, Prompts: worker.DefaultPromptContextExtractor()},
				TaskOwner:     "fixture",
				TaskCall: func(context.Context, string, json.RawMessage) (json.RawMessage, error) {
					return nil, errors.New("unexpected coordination before workflow refusal")
				},
				EngineFactory: func(string) (executor.RuntimeEngine, error) {
					return nil, errors.New("unexpected engine before workflow refusal")
				},
			},
		})
		tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return tool, nil }
		cmd := newTasksDispatchCommand()
		cmd.SetArgs([]string{"task", "--placement", placement, "--executor", "fixture", "--root", root, "--force"})
		if err := cmd.Execute(); err != nil {
			exitCommandError(err)
		}
		t.Fatal("expected refusal")
	}

	for _, placement := range []string{"pool", "adhoc"} {
		for _, tc := range []struct{ name, body, headline string }{
			{name: "duplicate_key", body: "process: {name: a}\ninitial: x\ninitial: y\n", headline: `at line 3: mapping key "initial" already defined at line 2. Then dispatch again.`},
			{name: "malformed", body: "process:\n  name: a\n states: x\n", headline: "at line 2: did not find expected key. Then dispatch again."},
		} {
			t.Run(placement+"/"+tc.name, func(t *testing.T) {
				root, err := filepath.EvalSymlinks(t.TempDir())
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.Join(root, ".weft", "process.yaml")
				if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(tc.body), 0600); err != nil {
					t.Fatal(err)
				}
				binary, err := os.Executable()
				if err != nil {
					t.Fatal(err)
				}
				cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestTasksDispatchReportsInvalidProjectWorkflow$")
				cmd.Env = append(os.Environ(), placementEnv+"="+placement, rootEnv+"="+root)
				var stdout, stderr bytes.Buffer
				cmd.Stdout, cmd.Stderr = &stdout, &stderr
				err = cmd.Run()
				want := "Error: dispatch_project_workflow_invalid: Fix the project workflow file " + path + " " + tc.headline + "\n"
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 2 || stderr.String() != want {
					t.Fatalf("want exit 2 and stderr %q; got %v stdout=%q stderr=%q", want, err, &stdout, &stderr)
				}
			})
		}
	}
}
