//go:build unix

package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	iexec "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/mcp"
	hostprocess "wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type resolutionGates struct{}

func (resolutionGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return &gate.RunResult{Accepted: true}, nil
}

func resolutionCode(t *testing.T, err error, want string) {
	t.Helper()
	var coded interface{ ReasonCode() string }
	if !errors.As(err, &coded) || coded.ReasonCode() != want {
		t.Fatalf("wanted typed %s, got %T: %v", want, err, err)
	}
	var unavailable *coreexec.EngineUnavailableError
	var required *coreexec.ExecutorRequiredError
	if want == coreexec.StageEngineUnavailable && !errors.As(err, &unavailable) {
		t.Fatalf("missing concrete EngineUnavailableError: %v", err)
	}
	if want == coreexec.ExecutorRequired && !errors.As(err, &required) {
		t.Fatalf("missing concrete ExecutorRequiredError: %v", err)
	}
}

func resolutionGit(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// The registry and config source are the real foreground composition seams.
// Only engine binaries and plugin-independent capabilities are fixtures.
func resolutionService(t *testing.T, settings string, workflow, taskBacked bool, definitions string, rawWorkflow ...string) (*dispatch.Service, string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	resolutionGit(t, root, "init", "-q")
	resolutionGit(t, root, "config", "user.name", "Fixture")
	resolutionGit(t, root, "config", "user.email", "fixture@example.invalid")
	writeDaemonYAML(t, root, definitions)
	if workflow {
		yaml := "process: {name: opaque}\ninitial: alpha\nstates:\n - {name: alpha, executor_action: compose, execution: " + settings + "}\n - {name: omega, terminal: true, terminal_kind: success}\ntransitions:\n - {from: alpha, to: [omega]}\n"
		if len(rawWorkflow) > 0 {
			yaml = rawWorkflow[0]
		}
		if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(yaml), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte(".weft/daemon.db*\n.weft/run-sessions/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	resolutionGit(t, root, "add", ".")
	resolutionGit(t, root, "commit", "-qm", "fixture")
	capture := filepath.Join(t.TempDir(), "argv")
	binary := filepath.Join(filepath.Dir(capture), "fixture-engine")
	script := `#!/bin/sh
set -eu
printf '%s\n' "$@" >> "${0%/*}/argv"
cat >/dev/null
session=''
while [ "$#" -gt 0 ]; do
 if [ "$1" = --session ]; then session="$2"; shift; fi
 shift
done
if [ -n "$session" ]; then
 id=$(basename "$session" .jsonl)
 printf '{"type":"session","version":3,"id":"%s","timestamp":"2026-10-20T00:00:00.000Z","cwd":"%s"}\n' "$id" "$PWD" > "$session"
fi
` + executortest.PiStreamScript(executortest.PiSuccess("fixture output"))
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	previous := appLookPath
	appLookPath = func(string) (string, error) { return binary, nil }
	t.Cleanup(func() { appLookPath = previous })
	registry, err := loadExecutorRegistry(root)
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := hostprocess.NewProcessResolver(t.Context(), root, nil)
	if err != nil {
		t.Fatal(err)
	}
	deps := dispatch.Deps{ProjectRoot: root, Registry: registry, ProcessResolver: resolver,
		ConfigSource: buildDispatchConfigSource(root),
		Adhoc: &dispatch.AdhocDeps{RuntimeInputs: runtimepath.Capture(), ExecutionSettingsVersion: coreexec.ExecutionSettingsVersion,
			StageIdentityResolver: resolutionIdentity{},
			Capabilities:          runcomposition.Capabilities{Gates: resolutionGates{}, Prompts: worker.DefaultPromptContextExtractor()},
			EngineFactory:         runcomposition.EngineFactoryFromRegistry(registry), LeaseTiming: &dispatch.AdhocLeaseTiming{TTL: time.Minute, RenewalCadence: 10 * time.Second}}}
	if taskBacked {
		policy := &resolutionTaskPolicy{root: root, current: "alpha"}
		deps.Hydration = &dispatch.DispatchDeps{Lifecycle: policy, Hydrator: resolutionHydrator{}}
		deps.WorkflowStartStateResolver = policy
		deps.PrerequisitePolicy = func(context.Context, dispatch.DispatchTask, bool) (dispatch.PrerequisiteResult, error) {
			return dispatch.PrerequisiteResult{MayBegin: true}, nil
		}
		deps.Adhoc.TaskOwner, deps.Adhoc.TaskCall = "fixture-owner", policy.call
		deps.Adhoc.ReferenceBootstrap = func(ctx context.Context, authority *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
			return authority.ReferenceBootstrap(ctx, "fixture-owner")
		}
	}
	return dispatch.NewService(deps), capture
}

type resolutionIdentity struct{}

func (resolutionIdentity) ResolveStageIdentity(context.Context, coreexec.RunStateContext, string, coreexec.AffinitySession) (worker.StageIdentity, error) {
	return worker.StageIdentity{Principal: "fixture-reviewer", PortabilityScope: "fixture-review-scope"}, nil
}

const resolutionIndependentWorkflow = `process: {name: opaque}
initial: alpha
states:
 - {name: alpha, executor_action: compose, execution: {engine: pi, model: author-model, session_affinity: alpha}}
 - {name: inspect, executor_action: inspect, execution: {engine: review-head, independent_of: alpha}}
 - {name: omega, terminal: true, terminal_kind: success}
transitions:
 - {from: alpha, to: [inspect]}
 - {from: inspect, to: [omega]}
`

func TestAdhocWorkflowConfiguredIndependentEngineAlias(t *testing.T) {

	s, capture := resolutionService(t, "", true, false, "executors:\n - {name: review-head, adapter: pi, model: reviewer-model:high, max_concurrent: 1}\n", resolutionIndependentWorkflow)
	out, err := s.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque work", Executor: "pi"}})
	if err != nil {
		t.Fatal(err)
	}
	argv, err := os.ReadFile(capture)
	if err != nil || !strings.Contains(string(argv), "author-model") || !strings.Contains(string(argv), "reviewer-model:high") {
		t.Fatalf("selected defaults or model isolation lost: %q %v", argv, err)
	}
	// The source root is carried by the retained result, outside the workspace.
	db, err := sql.Open("sqlite", filepath.Join(filepath.Dir(out.Result.RepositoryLocator), ".weft", "daemon.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var raw []byte
	if err = db.QueryRowContext(t.Context(), "SELECT state_json FROM run_states WHERE run_id=?", out.RunID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var state coreexec.RunState
	if err = json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	author := state.AffinitySessions["alpha"]
	if author.Engine != "pi" || author.Principal == "fixture-reviewer" || len(state.StageVisits) != 2 || state.StageVisits[1].ActorRef != "fixture-reviewer" {
		t.Fatalf("reviewer replaced author: %+v", state)
	}
}

func TestAdhocWorkflowIndependentMissingEngineEscalates(t *testing.T) {
	workflow := strings.ReplaceAll(resolutionIndependentWorkflow, "review-head", "missing-engine")
	service, _ := resolutionService(t, "", true, false, "executors: []\n", workflow)
	out, err := service.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque work", Executor: "pi"}})
	resolutionCode(t, err, coreexec.StageEngineUnavailable)
	if outcome, _ := dispatch.ClassifyOutcome(out, err); outcome != "escalated" {
		t.Fatalf("missing independent engine must preserve escalation: %s %v", outcome, err)
	}
}

func TestAdhocWorkflowBuiltinEngineWithoutDaemonEntry(t *testing.T) {
	for _, stageEngine := range []bool{false, true} {
		for _, taskBacked := range []bool{false, true} {
			t.Run(fmt.Sprint("stage-", stageEngine, "-task-", taskBacked), func(t *testing.T) {
				baseline, settings := "pi", "{model: fixture-model:high}"
				if stageEngine {
					baseline, settings = "codex", "{engine: pi, model: fixture-model:high}"
				}
				s, capture := resolutionService(t, settings, true, taskBacked, "executors:\n - {name: codex, adapter: codex, max_concurrent: 1}\n")
				input := dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque work", Executor: baseline}}
				if taskBacked {
					input.TaskID = "item"
				}
				out, err := s.Dispatch(t.Context(), input)
				if err != nil {
					t.Fatalf("built-in workflow engine must execute without daemon entry: %v", err)
				}
				argv, err := os.ReadFile(capture)
				if err != nil || !strings.Contains(string(argv), "fixture-model:high") || out.Observation == nil || !out.Observation.Terminal.Confirmed {
					t.Fatalf("engine not observed: argv=%q outcome=%+v err=%v", argv, out, err)
				}
			})
		}
	}
}

func TestAdhocWorkflowConfiguredEngineAlias(t *testing.T) {
	s, capture := resolutionService(t, "{model: fixture-model:high}", true, false, "executors:\n - {name: review-head, adapter: pi, max_concurrent: 1}\n")
	_, err := s.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque work", Executor: "review-head"}})
	if err != nil {
		t.Fatalf("declared engine alias must reach foreground adapter: %v", err)
	}
	if argv, err := os.ReadFile(capture); err != nil || !strings.Contains(string(argv), "fixture-model:high") {
		t.Fatalf("alias did not execute: %q %v", argv, err)
	}
}

func TestAdhocUnknownEngineTypedRefusal(t *testing.T) {
	for _, workflow := range []bool{true, false} {
		t.Run(fmt.Sprint("workflow-", workflow), func(t *testing.T) {
			s, capture := resolutionService(t, "{}", workflow, false, "executors: []\n")
			_, err := s.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque work", Executor: "missing-engine"}})
			resolutionCode(t, err, "STAGE_ENGINE_UNAVAILABLE")
			if _, err := os.Stat(capture); !os.IsNotExist(err) {
				t.Fatal("unknown engine executed")
			}
		})
	}
	t.Run("stage", func(t *testing.T) {
		s, capture := resolutionService(t, "{engine: missing-engine}", true, false, "executors: []\n")
		out, err := s.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque work", Executor: "pi"}})
		resolutionCode(t, err, "STAGE_ENGINE_UNAVAILABLE")
		if outcome, _ := dispatch.ClassifyOutcome(out, err); outcome != "failed" {
			t.Fatalf("typed cause changed settled outcome: %s %v", outcome, err)
		}
		if _, err := os.Stat(capture); !os.IsNotExist(err) {
			t.Fatal("unknown stage executed")
		}
	})
}

func TestAdhocNoWorkflowKnownEngine(t *testing.T) {
	s, capture := resolutionService(t, "", false, false, "executors: []\n")
	_, err := s.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque work", Executor: "pi", Model: "fixture:high"}})
	if err != nil {
		t.Fatal(err)
	}
	argv, err := os.ReadFile(capture)
	if err != nil || !strings.Contains(string(argv), "fixture:high") {
		t.Fatalf("flat engine did not execute: %q %v", argv, err)
	}
}

type resolutionQueue struct{ calls int }

func (q *resolutionQueue) Enqueue(context.Context, dispatch.LocalQueueSpec) error {
	q.calls++
	return nil
}

func TestOmittedExecutorTypedRefusal(t *testing.T) {
	for _, names := range [][]string{nil, {"a", "b"}} {
		_, err := dispatch.ResolveLocalEngine("", names)
		resolutionCode(t, err, "EXECUTOR_REQUIRED")
		r := iexec.NewExecutorRegistry()
		r.RegisterAdapter("fixture", func(iexec.ExecutorConfig) (iexec.Executor, error) { return nil, nil })
		for _, name := range names {
			if err := r.LoadFromConfig([]iexec.ExecutorConfig{{Name: name, Adapter: "fixture"}}); err != nil {
				t.Fatal(err)
			}
		}
		queue := &resolutionQueue{}
		err = dispatch.NewLocalEnqueuer(r, queue).SubmitTask(t.Context(), dispatch.EnqueueRequest{TaskID: "item"})
		resolutionCode(t, err, "EXECUTOR_REQUIRED")
		if queue.calls != 0 {
			t.Fatal("omitted engine enqueued ambiguously")
		}
	}
	for _, workflow := range []bool{true, false} {
		t.Run(fmt.Sprint("workflow-", workflow), func(t *testing.T) {
			s, _ := resolutionService(t, "{}", workflow, false, "executors: []\n")
			_, err := s.Dispatch(t.Context(), dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{Prompt: "opaque work"}})
			resolutionCode(t, err, "EXECUTOR_REQUIRED")
		})
	}
}

func TestConfiguredOverrideRefusedAtExecutionInitialization(t *testing.T) {
	for _, adapter := range []string{"pi", "missing-adapter"} {
		t.Run(adapter, func(t *testing.T) {
			root := t.TempDir()
			writeDaemonYAML(t, root, "executors:\n - {name: codex, adapter: "+adapter+", max_concurrent: 1}\n")
			previous := appLookPath
			appLookPath = func(name string) (string, error) {
				if name == "codex" {
					return "/fixture/codex", nil
				}
				return "", fmt.Errorf("fixture %s unavailable", name)
			}
			t.Cleanup(func() { appLookPath = previous })
			registry, err := loadExecutorRegistry(root)
			resolutionCode(t, err, "STAGE_ENGINE_UNAVAILABLE")
			if registry != nil || !strings.Contains(err.Error(), "no fallback") {
				t.Fatalf("partial registry or silent refusal: %v", err)
			}
			tool := initExecutors(root, "", mcp.DispatchDeps{}, nil, nil, nil, nil, nil, nil, runtimepath.Capture()).daemon
			_, err = tool.ForegroundDispatchService(nil).SnapshotConfig()
			resolutionCode(t, err, "STAGE_ENGINE_UNAVAILABLE")
		})
	}
}
