//go:build darwin || linux

package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/mcp"
)

type recordedDispatchInput struct {
	Task, Engine, Spec, Placement, ResultExpectation string
	Contract                                         executor.TaskContract
	Workflow                                         executor.WorkflowSpec
	HostAdhoc                                        bool
	LeaseTimeout, RenewalCadence                     time.Duration
	NextSequence                                     uint64
}

type dispatchParityQueue struct{ calls int }

func (q *dispatchParityQueue) SubmitTask(context.Context, dispatch.EnqueueRequest) error {
	q.calls++
	return nil
}

// The parity probe supplies a result in the managed fixture worktree.
type dispatchParityEngine struct{}

func (dispatchParityEngine) Execute(ctx context.Context, _ executor.TaskLease, workspace *executor.Workspace) (gate.StageOutput, error) {
	path := filepath.Join(workspace.RootDir, "result.txt")
	body, err := os.ReadFile(path)
	if err != nil {
		return gate.StageOutput{}, err
	}
	if err := os.WriteFile(path, append(body, "fixture stage\n"...), 0600); err != nil { // #nosec G703 -- The managed workspace is under the test runtime directory created by t.TempDir, with a fixed basename.
		return gate.StageOutput{}, err
	}
	cmd := exec.CommandContext(ctx, "git", "-c", "maintenance.auto=false", "-c", "commit.gpgsign=false",
		"-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qam", "fixture")
	cmd.Dir = workspace.RootDir
	if output, err := cmd.CombinedOutput(); err != nil {
		return gate.StageOutput{}, fmt.Errorf("commit parity fixture: %w: %s", err, output)
	}
	return gate.StageOutput{Stage: "work", Data: "fixture committed"}, nil
}

func TestDispatchAdhocRunOnceParity(t *testing.T) {
	root, _, _, adhoc, deps := cliWorkflowFixture(t)
	repository := cliFixtureGit(t, root, "rev-parse", "--absolute-git-dir")
	adhoc.EngineFactory = func(string) (executor.RuntimeEngine, error) { return dispatchParityEngine{}, nil }
	var inputs []recordedDispatchInput
	runIDs, tokens := make(map[string]bool), make(map[string]bool)
	adhoc.WrapRunOnce = func(next dispatch.RunOnceFunc) dispatch.RunOnceFunc {
		return func(ctx context.Context, input worker.RunInput) (worker.RunObservation, error) {
			lease := input.Lease
			if input.Authority == nil || lease.Run.RunID == "" || lease.LeaseToken == "" || lease.LeaseGeneration == "" ||
				lease.Run.Attempt != 1 || runIDs[lease.Run.RunID] || tokens[lease.LeaseToken] {
				t.Fatal("run-once input lacks independent run and lease authority")
			}
			runIDs[lease.Run.RunID], tokens[lease.LeaseToken] = true, true
			if lease.Workflow == nil {
				t.Fatal("run-once input lacks the selected workflow")
			}
			inputs = append(inputs, recordedDispatchInput{
				Task: lease.TaskID, Engine: lease.RequiredEngine, Spec: string(lease.TaskSpec), Placement: lease.Run.Placement,
				ResultExpectation: input.ResultExpectation, Contract: lease.Contract, Workflow: *lease.Workflow,
				HostAdhoc: input.HostAdhoc, LeaseTimeout: lease.LeaseTimeout, RenewalCadence: input.RenewalCadence, NextSequence: input.NextSequence,
			})
			return next(ctx, input)
		}
	}
	queue := &dispatchParityQueue{}
	deps.LocalEnqueuer, deps.Enqueuer = queue, queue
	tool := mcp.NewDaemonToolWithDeps(nil, deps)
	setDispatchParityCLI(t, tool)
	const prompt = "fixture work"
	out := &bytes.Buffer{}
	tasksDispatchCmd.SetOut(out)
	tasksDispatchCmd.SetArgs([]string{"--placement", "adhoc", "--prompt", prompt, "--executor", "fixture",
		"--model", "fixture-model", "--workflow", "cli-fixture", "--root", root})
	if err := tasksDispatchCmd.Execute(); err != nil {
		t.Fatalf("CLI ad hoc dispatch: %v\n%s", err, out)
	}
	if len(inputs) != 1 || !strings.Contains(out.String(), "outcome=completed") || !strings.Contains(out.String(), repository) {
		t.Fatalf("CLI RunOnce calls=%d outcome=%s", len(inputs), out)
	}
	text := dispatchParityMCP(t, tool, map[string]any{
		"action": "enqueue", "placement": "adhoc", "prompt": prompt, "executor": "fixture",
		"model": "fixture-model", "workflow": "cli-fixture", "root": root,
	})
	var outcome mcp.AdhocDispatchResult
	if err := json.Unmarshal([]byte(text), &outcome); err != nil {
		t.Fatal(err)
	}
	if len(inputs) != 2 || outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed ||
		outcome.Result == nil || outcome.Result.RepositoryLocator != repository || queue.calls != 0 {
		t.Fatalf("MCP RunOnce calls=%d pool calls=%d outcome=%s", len(inputs)-1, queue.calls, text)
	}
	first := inputs[0]
	if !reflect.DeepEqual(first, inputs[1]) || first.Task != "" || first.Engine != "fixture" ||
		!strings.Contains(first.Spec, prompt) || first.Contract.Model != "fixture-model" ||
		first.Workflow.ProcessName != "cli-fixture" || first.Workflow.ProcessYAML != cliFixtureWorkflow ||
		first.Workflow.StartState != "first" || !first.HostAdhoc || first.Placement != "adhoc" ||
		first.Contract.WorkspaceMode != "worktree" || first.NextSequence != 1 || first.ResultExpectation != "workspace_result" {
		t.Fatalf("prepared request mismatch: CLI=%+v MCP=%+v", first, inputs[1])
	}
	t.Log("recorded one equivalent prepared RunOnce input per surface")
}
