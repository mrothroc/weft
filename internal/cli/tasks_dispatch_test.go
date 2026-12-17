package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
	fixtureresolver "wefthq.dev/weft/internal/testutil/processfixture/resolver"

	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
)

// dispatchTestHydrator builds a minimal quest for the enqueued task id so the
// dispatch path hydrates without a full plugin store.
type dispatchTestHydrator struct{}

func (dispatchTestHydrator) Hydrate(_ context.Context, contextMap map[string]any) (*iexecutor.Quest, error) {
	taskID, _ := contextMap["task_id"].(string)
	return &iexecutor.Quest{
		Task: iexecutor.TaskIdentity{ID: taskID, Title: "dispatch round-trip"},
	}, nil
}

// TestDispatchParamsFromFlagsValidation covers the CLI-side argument validation
// that fails fast before any dispatch is attempted.
func TestDispatchParamsFromFlagsValidation(t *testing.T) {
	resetDispatchFlags := func() {
		for _, name := range []string{"prompt", "project-id", "executor", "provider-options"} {
			_ = tasksDispatchCmd.Flags().Set(name, "")
		}
		_ = tasksDispatchCmd.Flags().Set("force", "false")
	}
	t.Cleanup(resetDispatchFlags)

	tests := []struct {
		name      string
		args      []string
		flags     map[string]string
		wantErr   string
		wantOpts  map[string]string
		wantTask  string
		wantForce bool
	}{
		{name: "neither task-id nor prompt", args: nil, wantErr: "task-id argument or --prompt"},
		{name: "both task-id and prompt", args: []string{"t1"}, flags: map[string]string{"prompt": "do it"}, wantErr: "not both"},
		{name: "prompt without project-id", args: nil, flags: map[string]string{"prompt": "do it"}, wantErr: "--project-id is required"},
		{name: "invalid provider-options", args: []string{"t1"}, flags: map[string]string{"provider-options": "not-json"}, wantErr: "invalid --provider-options"},
		{
			name:      "valid task-id with options",
			args:      []string{"t1"},
			flags:     map[string]string{"executor": "codex", "force": "true", "provider-options": `{"k":"v","n":3}`},
			wantTask:  "t1",
			wantForce: true,
			wantOpts:  map[string]string{"k": "v", "n": "3"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resetDispatchFlags()
			for k, v := range tc.flags {
				if err := tasksDispatchCmd.Flags().Set(k, v); err != nil {
					t.Fatalf("set flag %s: %v", k, err)
				}
			}
			params, err := dispatchParamsFromFlags(tasksDispatchCmd, tc.args)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if params.TaskID != tc.wantTask {
				t.Fatalf("TaskID = %q, want %q", params.TaskID, tc.wantTask)
			}
			if params.Force != tc.wantForce {
				t.Fatalf("Force = %v, want %v", params.Force, tc.wantForce)
			}
			if len(params.ProviderOptions) != len(tc.wantOpts) {
				t.Fatalf("ProviderOptions = %v, want %v", params.ProviderOptions, tc.wantOpts)
			}
			for k, want := range tc.wantOpts {
				if got := params.ProviderOptions[k]; got != want {
					t.Fatalf("ProviderOptions[%q] = %q, want %q", k, got, want)
				}
			}
		})
	}
}

// TestTasksDispatchEnqueueLeaseRoundTrip is the acceptance test for
// `weft tasks dispatch`: it drives the ACTUAL registered CLI command (proving
// the command exists on the CLI surface, not only MCP), which enqueues the task
// through the shared DispatchTask seam onto the local worker queue, and then a
// worker leases that exact item (enqueue -> lease round-trip). The command
// reuses the existing MCP enqueue implementation — no queue/lease code is
// reimplemented in the command.
//
// AC path: cd ../weft && go test ./internal/cli -run TestTasksDispatchEnqueueLeaseRoundTrip -count=1
func TestTasksDispatchEnqueueLeaseRoundTrip(t *testing.T) {
	ctx := context.Background()
	const taskID = "task-dispatch-roundtrip"

	// Real DaemonTool and bundled provider exercise guarded enqueue and worker
	// acquisition through the registered CLI command.
	reg := iexecutor.NewExecutorRegistry()
	reg.RegisterAdapter("noop", func(iexecutor.ExecutorConfig) (iexecutor.Executor, error) {
		return iexecutor.NewMockExecutor(), nil
	})
	if err := reg.LoadFromConfig([]iexecutor.ExecutorConfig{{Name: "codex", Adapter: "noop"}}); err != nil {
		t.Fatalf("LoadFromConfig: %v", err)
	}
	root := t.TempDir()
	queue := newDispatchProviderQueue(t, root, taskID)
	// No DispatchLifecycle and no PrerequisitePolicy are wired: this minimal
	// tool exercises no SDLC prerequisite enforcement, so an existing-task
	// dispatch proceeds unimpeded (the enqueue->lease round-trip under test).
	// handleEnqueue only fails closed when enforcement is EXPECTED — a wired
	// lifecycle with a missing policy — which is not this configuration.
	dispatchDeps := mcp.DispatchDeps{Hydrator: dispatchTestHydrator{}}
	tool := mcp.NewDaemonToolWithDeps(reg, mcp.DaemonToolDeps{ProjectRoot: root,
		LocalEnqueuer:   mcp.NewLocalEnqueuer(reg, queue),
		DispatchDeps:    &dispatchDeps,
		ProcessResolver: fixtureresolver.New(t),
	})

	// Point the CLI command at the wired tool, then drive the real command.
	prev := tasksDispatchInvokerFactory
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) { return tool, nil }
	t.Cleanup(func() { tasksDispatchInvokerFactory = prev })

	var out bytes.Buffer
	tasksDispatchCmd.SetOut(&out)
	tasksDispatchCmd.SetErr(&out)
	tasksDispatchCmd.SetContext(ctx)
	tasksDispatchCmd.SetArgs([]string{taskID, "--executor", "codex", "--force", "--workflow", "simple-pipeline"})
	t.Cleanup(func() {
		tasksDispatchCmd.SetArgs(nil)
		tasksDispatchCmd.SetOut(nil)
		tasksDispatchCmd.SetErr(nil)
	})

	if err := tasksDispatchCmd.Execute(); err != nil {
		t.Fatalf("weft tasks dispatch failed: %v\noutput: %s", err, out.String())
	}

	// A running worker leases the enqueued item.
	leased, err := queue.lease()
	if err != nil {
		t.Fatalf("worker lease: %v (dispatch did not enqueue the task)", err)
	}
	if leased.TaskID != taskID {
		t.Fatalf("leased task ID = %q, want %q (enqueue->lease round-trip)", leased.TaskID, taskID)
	}
}

func TestDispatchAdmissionKeyFlag(t *testing.T) {
	keyFlag := tasksDispatchCmd.Flags().Lookup("admission-key")
	promptFlag := tasksDispatchCmd.Flags().Lookup("prompt")
	previousKey, keyChanged := keyFlag.Value.String(), keyFlag.Changed
	previousPrompt, promptChanged := promptFlag.Value.String(), promptFlag.Changed
	t.Cleanup(func() {
		if err := keyFlag.Value.Set(previousKey); err != nil {
			t.Error(err)
		}
		keyFlag.Changed = keyChanged
		if err := promptFlag.Value.Set(previousPrompt); err != nil {
			t.Error(err)
		}
		promptFlag.Changed = promptChanged
	})
	if err := tasksDispatchCmd.Flags().Set("prompt", ""); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, input, want string
		supplied, refused bool
	}{
		{"omitted", "", "", false, false},
		{"forwarded", "producer-operation", "producer-operation", true, false},
		{"trimmed", " \tproducer-operation\n ", "producer-operation", true, false},
		{"explicit-empty", "", "", true, true},
		{"whitespace", " \t\n ", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := keyFlag.Value.Set(tc.input); err != nil {
				t.Fatal(err)
			}
			keyFlag.Changed = tc.supplied
			p, err := dispatchParamsFromFlags(tasksDispatchCmd, []string{"task"})
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "--admission-key must not be blank") {
					t.Fatalf("expected blank admission-key refusal, got params=%+v error=%v", p, err)
				}
				return
			}
			if err != nil || p.AdmissionKey != tc.want {
				t.Fatalf("admission key not normalized: params=%+v error=%v, want %q", p, err, tc.want)
			}
		})
	}
}

func TestTasksDispatchPushTargetHelp(t *testing.T) {
	flags := tasksDispatchCmd.Flags()
	for name, want := range map[string]string{"target": "active queue", "executor": "push-based remote"} {
		usage := flags.Lookup(name).Usage
		if !strings.Contains(usage, want) || !strings.Contains(usage, "remote") || strings.Contains(usage, "cloud") {
			t.Errorf("--%s usage = %q, want %q and neutral remote terminology", name, usage, want)
		}
	}
}

// TestTasksDispatchTaskIDFlagSelectsTask proves --task-id and its --id alias
// select the task through the registered dispatch command, matching the
// positional form, and that disagreeing selectors are refused before dispatch.
func TestTasksDispatchTaskIDFlagSelectsTask(t *testing.T) {
	prior := tasksDispatchInvokerFactory
	t.Cleanup(func() { tasksDispatchInvokerFactory = prior })

	t.Run("task-id flag on command", func(t *testing.T) {
		var got mcp.DispatchParams
		calls := 0
		tasksDispatchInvokerFactory = func() (dispatchInvoker, error) {
			return namedDispatchInvoker(func(_ context.Context, p mcp.DispatchParams) (string, error) {
				calls++
				got = p
				return "accepted", nil
			}), nil
		}
		cmd := newTasksDispatchCommand()
		cmd.SetArgs([]string{"--task-id", "task-flag", "--placement", "pool", "--executor", "codex"})
		var out bytes.Buffer
		cmd.SetOut(&out)
		if err := cmd.Execute(); err != nil {
			t.Fatalf("dispatch with --task-id failed: %v", err)
		}
		if calls != 1 || got.TaskID != "task-flag" || got.Placement != "pool" {
			t.Fatalf("dispatched params = %+v calls=%d, want TaskID task-flag on pool", got, calls)
		}
	})

	t.Run("adhoc task-id flag selects task", func(t *testing.T) {
		cmd := newTasksDispatchCommand()
		if err := cmd.ParseFlags([]string{"--task-id", "task-adhoc", "--placement", "adhoc", "--executor", "fixture"}); err != nil {
			t.Fatalf("parse adhoc flags: %v", err)
		}
		params, err := dispatchParamsFromFlags(cmd, cmd.Flags().Args())
		if err != nil {
			t.Fatalf("dispatch params: %v", err)
		}
		if params.TaskID != "task-adhoc" || params.Placement != "adhoc" {
			t.Fatalf("params = %+v, want TaskID task-adhoc on adhoc", params)
		}
	})

	for _, tc := range []struct {
		name    string
		args    []string
		want    string
		wantErr string
	}{
		{name: "id alias", args: []string{"--id", "task-alias"}, want: "task-alias"},
		{name: "positional", args: []string{"task-positional"}, want: "task-positional"},
		{name: "same positional and task-id", args: []string{"task-same", "--task-id", "task-same"}, want: "task-same"},
		{name: "same task-id and id", args: []string{"--task-id", "task-same", "--id", "task-same"}, want: "task-same"},
		{name: "positional and task-id disagree", args: []string{"task-one", "--task-id", "task-two"}, wantErr: "conflicting task-id"},
		{name: "positional and id disagree", args: []string{"task-one", "--id", "task-two"}, wantErr: "conflicting task-id"},
		{name: "task-id and id disagree", args: []string{"--task-id", "task-one", "--id", "task-two"}, wantErr: "conflicting task-id"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			tasksDispatchInvokerFactory = func() (dispatchInvoker, error) {
				return namedDispatchInvoker(func(_ context.Context, p mcp.DispatchParams) (string, error) {
					calls++
					if p.TaskID != tc.want {
						t.Errorf("TaskID = %q, want %q", p.TaskID, tc.want)
					}
					return "accepted", nil
				}), nil
			}
			cmd := newTasksDispatchCommand()
			args := append(append([]string(nil), tc.args...), "--placement", "pool", "--executor", "codex")
			cmd.SetArgs(args)
			var out bytes.Buffer
			cmd.SetOut(&out)
			cmd.SetErr(&out)
			err := cmd.Execute()
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				if calls != 0 {
					t.Fatalf("conflicting selectors dispatched %d times", calls)
				}
				return
			}
			if err != nil {
				t.Fatalf("dispatch failed: %v", err)
			}
			if calls != 1 {
				t.Fatalf("dispatch calls = %d, want 1", calls)
			}
		})
	}
}

func TestTasksDispatchTaskIDFlagsInHelp(t *testing.T) {
	cmd := newTasksDispatchCommand()
	help := cmd.Long + "\n" + cmd.UsageString()
	for _, want := range []string{"--task-id", "--id"} {
		if !strings.Contains(help, want) {
			t.Errorf("dispatch help omits %q", want)
		}
	}
}

func TestDispatchCommitIdentityFlag(t *testing.T) {
	const pair = "CLI User <cli@example.invalid>"
	for _, tc := range []struct {
		placement, value string
		valid            bool
	}{
		{"adhoc", pair, true}, {"adhoc", "", false}, {"adhoc", "CLI User", false}, {"pool", pair, false}, {"custom", pair, false},
	} {
		cmd := newTasksDispatchCommand()
		if err := cmd.ParseFlags([]string{"--placement", tc.placement, "--commit-identity", tc.value}); err != nil {
			t.Fatal(err)
		}
		got, err := dispatchParamsFromFlags(cmd, []string{"item"})
		if (err == nil) != tc.valid || tc.valid && got.CommitIdentity.String() != pair {
			t.Errorf("placement %s value %q: identity %v error %v", tc.placement, tc.value, got.CommitIdentity, err)
		}
	}
}
