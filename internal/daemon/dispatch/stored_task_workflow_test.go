//go:build unix

package dispatch_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch/adhoctest"

	core "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/internal/daemon/dispatch"
)

const storedWorkflowRemedy = "Supply --workflow <name> or configure the task project's process_name or active project workflow file, then dispatch again."

const storedTaskWorkflow = `process: {name: opaque-baseline}
initial: alpha
states:
 - {name: alpha, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [done]}
`

type missingProjectWorkflow struct{ dispatch.DispatchLifecycle }

func (missingProjectWorkflow) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "", nil
}

type storedWorkflowEngine struct {
	calls    int
	workflow *core.WorkflowSpec
}

func (e *storedWorkflowEngine) Execute(_ context.Context, lease core.TaskLease, _ *core.Workspace) (gate.StageOutput, error) {
	e.calls++
	e.workflow = lease.Workflow
	return gate.StageOutput{Stage: "work", Data: "fixture"}, nil
}

func storedWorkflowFixture(t *testing.T) (dispatch.Deps, *collaborators, *storedWorkflowEngine) {
	t.Helper()
	deps, _, _ := adhoctest.Ranged(t, storedTaskWorkflow, &adhoctest.ContentGate{})
	engine := &storedWorkflowEngine{}
	deps.Adhoc.GateNames = nil
	deps.Adhoc.EngineFactory = func(string) (core.RuntimeEngine, error) { return engine, nil }
	queue := &collaborators{}
	deps.Enqueuer, deps.WorkSessionBeginner = queue, queue
	return deps, queue, engine
}

func removeStoredWorkflow(t *testing.T, deps *dispatch.Deps) {
	t.Helper()
	if err := os.Remove(filepath.Join(deps.ProjectRoot, ".weft", "process.yaml")); err != nil {
		t.Fatal(err)
	}
	adhoctest.Git(t, deps.ProjectRoot, "add", "-u")
	adhoctest.Git(t, deps.ProjectRoot, "commit", "-qm", "remove workflow")
	deps.Hydration.Lifecycle = missingProjectWorkflow{deps.Hydration.Lifecycle}
}

func TestStoredTaskDispatchRequiresWorkflow(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		t.Run(placement, func(t *testing.T) {
			deps, queue, engine := storedWorkflowFixture(t)
			removeStoredWorkflow(t, &deps)
			assertStoredWorkflowRefusal(t, deps, queue, engine, dispatch.DispatchInput{
				Placement: placement, EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture"},
			})
			if _, err := os.Stat(filepath.Join(deps.ProjectRoot, ".weft", "daemon.db")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("refusal created a dispatch journal: %v", err)
			}
		})
	}
}

func TestStoredTaskDispatchPreservesExplicitWorkflowErrors(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		for _, scenario := range []struct {
			name, diagnostic string
			activeWorkflow   bool
		}{
			{name: "unknown", diagnostic: `unknown process "simple-pipeline"`},
			{name: "collision", diagnostic: `requested process "simple-pipeline" conflicts with active workflow file`, activeWorkflow: true},
		} {
			t.Run(placement+"/"+scenario.name, func(t *testing.T) {
				deps, queue, engine := storedWorkflowFixture(t)
				if !scenario.activeWorkflow {
					removeStoredWorkflow(t, &deps)
				}
				service := dispatch.NewService(deps)
				const name = "simple-pipeline"
				_, _, resolverErr := service.ResolveWorkflowSpec(name)
				if resolverErr == nil || !strings.Contains(resolverErr.Error(), scenario.diagnostic) {
					t.Fatalf("fixture resolver error = %v, want %q", resolverErr, scenario.diagnostic)
				}
				want := resolverErr.Error()
				if placement == "pool" {
					want = fmt.Sprintf("failed to resolve workflow %q: %s", name, want)
				}
				out, err := service.Dispatch(t.Context(), dispatch.DispatchInput{
					Placement: placement, EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: name, Force: true},
				})
				var refusal *dispatch.WorkflowRequiredError
				if err == nil || errors.As(err, &refusal) || err.Error() != want {
					t.Fatalf("got %T: %v; want the original explicit workflow error %q", err, err, want)
				}
				if out.RunID != "" || len(queue.effects) != 0 || engine.calls != 0 {
					t.Fatalf("explicit refusal produced effects: run=%q queue=%v engine=%d", out.RunID, queue.effects, engine.calls)
				}
			})
		}
	}
}

func TestForcedStoredTaskRequiresWorkflow(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		t.Run(placement, func(t *testing.T) {
			deps, queue, engine := storedWorkflowFixture(t)
			priorInput := dispatch.DispatchInput{Placement: "pool", EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", AdmissionKey: "prior"}}
			prior, err := dispatch.NewService(deps).Dispatch(t.Context(), priorInput)
			if err != nil || prior.Queue == nil {
				t.Fatalf("seed prior acceptance: %+v %v", prior, err)
			}
			removeStoredWorkflow(t, &deps)
			assertStoredWorkflowRefusal(t, deps, queue, engine, dispatch.DispatchInput{
				Placement: placement, EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", AdmissionKey: "fresh", Force: true},
			})
			db, err := sql.Open("sqlite", filepath.Join(deps.ProjectRoot, ".weft", "daemon.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close() }()
			var count int
			if err := db.QueryRowContext(t.Context(), "SELECT count(*) FROM dispatch_admissions").Scan(&count); err != nil || count != 1 {
				t.Fatalf("prior admission count=%d err=%v", count, err)
			}
			replay, err := dispatch.NewService(deps).Dispatch(t.Context(), priorInput)
			if err != nil || replay.RunID != prior.RunID || len(queue.requests) != 1 || len(queue.ends) != 0 {
				t.Fatalf("prior acceptance changed: %+v err=%v requests=%d ended=%v", replay, err, len(queue.requests), queue.ends)
			}
		})
	}
}

func assertStoredWorkflowRefusal(t *testing.T, deps dispatch.Deps, queue *collaborators, engine *storedWorkflowEngine, input dispatch.DispatchInput) {
	t.Helper()
	policyCalls, taskCalls, mints := 0, 0, 0
	deps.PrerequisitePolicy = func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
		policyCalls++
		return dispatch.PrerequisiteResult{MayBegin: true}, nil
	}
	taskCall := deps.Adhoc.TaskCall
	deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		taskCalls++
		return taskCall(ctx, method, raw)
	}
	deps.MintRunID = func() string {
		mints++
		return "unexpected-run"
	}
	effects := len(queue.effects)
	out, err := dispatch.NewService(deps).Dispatch(t.Context(), input)
	var refusal interface {
		Reason() string
		Remedy() string
	}
	if !errors.As(err, &refusal) || refusal.Reason() != "dispatch_workflow_required" || refusal.Remedy() != storedWorkflowRemedy {
		if out.Queue != nil {
			t.Fatalf("want exact workflow refusal; got status=%s hint=%q err=%v", out.Queue.Status, out.Queue.Hint, err)
		}
		t.Fatalf("want exact workflow refusal; got observation=%v engine_calls=%d err=%v", out.Observation, engine.calls, err)
	}
	if out.RunID != "" || out.Queue != nil || out.Observation != nil || len(queue.effects) != effects || engine.calls != 0 || mints != 0 || policyCalls != 0 || taskCalls != 0 {
		t.Fatalf("refusal produced effects: run=%q queue=%v engine=%d mints=%d policy=%d task_calls=%d", out.RunID, queue.effects[effects:], engine.calls, mints, policyCalls, taskCalls)
	}
}

func TestForcedStoredTaskResolvesWorkflowAndKeepsPrerequisiteOverride(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		t.Run(placement, func(t *testing.T) {
			deps, queue, engine := storedWorkflowFixture(t)
			var seen []bool
			deps.PrerequisitePolicy = func(_ context.Context, _ dispatch.DispatchTask, force bool) (dispatch.PrerequisiteResult, error) {
				seen = append(seen, force)
				return dispatch.PrerequisiteResult{MayBegin: force, Reason: "fixture prerequisite"}, nil
			}
			svc := dispatch.NewService(deps)
			input := dispatch.DispatchInput{Placement: placement, EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture"}}
			if _, err := svc.Dispatch(t.Context(), input); err == nil {
				t.Fatal("ordinary request bypassed the prerequisite")
			}
			input.Force = true
			out, err := svc.Dispatch(t.Context(), input)
			if err != nil || len(seen) != 2 || seen[0] || !seen[1] {
				t.Fatalf("forced admission: err=%v policy force values=%v", err, seen)
			}
			switch placement {
			case "pool":
				if out.Queue == nil || len(queue.requests) != 1 || queue.requests[0].Workflow == nil || queue.requests[0].Workflow.ProcessYAML != storedTaskWorkflow {
					t.Fatalf("forced pool admission omitted the workflow: %+v", out.Queue)
				}
			case "adhoc":
				if out.Observation == nil || out.Observation.Mode != "workflow" || engine.calls != 1 {
					t.Fatalf("forced ad hoc admission omitted the workflow: %+v engine_calls=%d", out.Observation, engine.calls)
				}
			}
		})
	}
}

type workflowPromptCreator struct{ calls int }

func (c *workflowPromptCreator) CreateTask(context.Context, string, string, string, string) (string, error) {
	c.calls++
	return "item", nil
}

func TestPromptDispatchStillAllowsNoWorkflow(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		t.Run(placement, func(t *testing.T) {
			deps, queue, engine := storedWorkflowFixture(t)
			removeStoredWorkflow(t, &deps)
			creator := &workflowPromptCreator{}
			deps.TaskCreator = creator
			out, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{
				Placement: placement, EnqueueInput: dispatch.EnqueueInput{Prompt: "fixture prompt", ProjectID: "project", Executor: "fixture", Force: true},
			})
			if err != nil {
				t.Fatal(err)
			}
			if placement == "pool" {
				if out.Queue == nil || creator.calls != 1 || len(queue.requests) != 1 || queue.requests[0].Workflow != nil {
					t.Fatalf("pool prompt did not produce a flat acceptance: %+v creates=%d", out.Queue, creator.calls)
				}
			} else if out.Observation == nil || out.Observation.Mode != "no-workflow" || engine.calls != 1 || engine.workflow != nil || creator.calls != 0 {
				t.Fatalf("taskless prompt changed: %+v calls=%d creates=%d", out.Observation, engine.calls, creator.calls)
			}
		})
	}
}

func TestStoredTaskWorkflowValidationBeforeEffects(t *testing.T) {
	for _, placement := range []string{"pool", "adhoc"} {
		for _, name := range []string{"", "opaque-baseline"} {
			for _, force := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/force=%t", placement, name, force), func(t *testing.T) {
					deps, queue, engine := storedWorkflowFixture(t)
					decline := errors.New("incompatible workflow")
					deps.ValidateTaskWorkflow = func(_ context.Context, process, raw string) error {
						if process != "opaque-baseline" || raw != storedTaskWorkflow {
							t.Fatal("wrong validation snapshot")
						}
						return decline
					}
					out, err := dispatch.NewService(deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: placement, EnqueueInput: dispatch.EnqueueInput{TaskID: "item", Executor: "fixture", Workflow: name, Force: force}})
					if !errors.Is(err, decline) || out.RunID != "" || len(queue.effects) != 0 || engine.calls != 0 {
						t.Fatalf("run=%q effects=%v calls=%d err=%v", out.RunID, queue.effects, engine.calls, err)
					}
				})
			}
		}
	}
}
