//go:build unix

package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/daemon/taskcoord"
	hostexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/pluginruntime"
	"wefthq.dev/weft/internal/process"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
	"wefthq.dev/weft/plugins/weft-local/internal/storage"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/workflow"
)

type continuationEngine struct{ calls int }

func (e *continuationEngine) Execute(ctx context.Context, l executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.calls++
	// An in-memory engine has no descendants. Supply its synchronous invocation
	// receipt so the finalizer can attest the parked workspace.
	drain := executor.AttemptDrainFromContext(ctx)
	if err := drain.Register(ctx, "fixture"); err != nil {
		return gate.StageOutput{}, err
	}
	if err := drain.Finished(ctx, execproc.ProcessEvidence{Nonce: "fixture", DrainKnown: true, Joined: true}); err != nil {
		return gate.StageOutput{}, err
	}
	if e.calls == 1 {
		return gate.StageOutput{}, fixtureEscalation()
	}
	if l.ParkedStart == nil || len(l.ResumeDecisions) != 1 || !strings.Contains(l.ResumeDecisions[0].Answer, "blue") || ws.ManagedIdentity.BaseCommit != l.ParkedStart.Result.HeadCommit {
		return gate.StageOutput{}, errors.New("missing continuation")
	}
	return gate.StageOutput{Stage: "work", Data: "done"}, nil
}

func TestContinuationAdhoc(t *testing.T) {
	for _, variant := range []string{"legacy", "staged", "missing", "pool"} {
		t.Run(variant, func(t *testing.T) { testContinuationAdhoc(t, variant) })
	}
}
func testContinuationAdhoc(t *testing.T, variant string) {
	f := newCoordFixture(t)
	old := f.request(t, "reserve")
	if err := f.host.RecordIntent(t.Context(), f.adapter.Grant, taskcoord.Operation(old), adhoclease.Acquiring); err != nil {
		t.Fatal(err)
	}
	if err := f.host.Fence(t.Context(), f.adapter.Grant); err != nil {
		t.Fatal(err)
	}
	if err := f.host.AbandonUnadmitted(t.Context(), f.adapter.Grant, f.adapter.Binding, taskcoord.Operation(old)); err != nil {
		t.Fatal(err)
	}
	body := taskBackedSingleStageWorkflow
	if variant == "staged" {
		body = strings.Replace(body, "executor_action: implement", "executor_action: implement, execution: {engine: fixture}", 1)
	}

	if err := os.WriteFile(filepath.Join(f.root, ".weft", "process.yaml"), []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", f.root}, args...)...)
		cmd.Env = f.environ(t)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(f.root, ".gitignore"), []byte(".weft/*.db*\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "delivery.txt"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	git("add", ".")
	git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "initial")
	p, err := weftlocal.New("", weftlocal.WithStore(f.store), weftlocal.WithProjectRoot(f.root), weftlocal.WithRuntimeInputs(f.runtimeInputs(t)))
	if err != nil {
		t.Fatal(err)
	}
	b, err := newDaemonDispatchMCPBackend(p)
	if err != nil {
		t.Fatal(err)
	}
	reads := adhocReadPorts{b}
	resolver, err := process.NewProcessResolver(t.Context(), f.root, nil)
	if err != nil {
		t.Fatal(err)
	}

	engine := &continuationEngine{}
	deps := dispatch.Deps{ProjectRoot: f.root, ProcessResolver: resolver, WorkflowStartStateResolver: reads, Hydration: &dispatch.DispatchDeps{Lifecycle: reads, Hydrator: reads}, PrerequisitePolicy: func(ctx context.Context, task dispatch.DispatchTask, force bool) (dispatch.PrerequisiteResult, error) {
		row, err := f.store.GetTask(ctx, task.ID)
		if err != nil {
			return dispatch.PrerequisiteResult{}, err
		}
		res, err := b.prerequisites.CheckPrerequisites(ctx, row, force)
		return dispatch.PrerequisiteResult{MayBegin: res.MayBegin, Reason: res.Reason}, err
	}, Adhoc: &dispatch.AdhocDeps{Continuation: true, RuntimeInputs: f.runtimeInputs(t), Capabilities: runcomposition.Capabilities{Gates: runcomposition.GateRunner(nil), Prompts: workflow.NewPromptContextExtractor()}, EngineFactory: func(string) (executor.RuntimeEngine, error) { return engine, nil }, TaskOwner: "weft-local", TaskCall: f.adapter.Call, ReferenceBootstrap: func(context.Context, *adhoclease.Store) (daemonproto.AdhocIssuerBootstrap, error) {
		return f.adapter.Bootstrap, nil
	}}}

	deps.Adhoc.ExecutionSettingsVersion = executor.ExecutionSettingsVersion
	deps.BootConfig.ExecutorDefaults = executor.ExecutionSettingsSnapshot{"fixture": {Adapter: "claude", Model: "test-model"}}
	call := deps.Adhoc.TaskCall
	deps.Adhoc.TaskCall = func(ctx context.Context, method string, raw json.RawMessage) (json.RawMessage, error) {
		if method == daemonproto.MethodRunContinuationV1 {
			return p.RunContinuation(ctx, raw)
		}
		return call(ctx, method, raw)
	}
	engineName := "fixture"
	if variant == "pool" {
		engineName = poolFixtureEngine
		var queue dispatch.TaskEnqueuer
		h := newPoolFixture(t, f, body, func(_ *poolCharacterization, q *mcp.ProtocolEnqueuer) dispatch.TaskEnqueuer { queue = q; return q })
		router := h.framedRouter(h.control)
		deps.Enqueuer = queue
		deps.ConsumerLiveness = h.consumer
		deps.WorkSessionBeginner = pluginruntime.NewProtocolWorkSessionBeginner(router)
		registry := hostexecutor.NewExecutorRegistry()
		registry.RegisterAdapter("pool-fixture", func(hostexecutor.ExecutorConfig) (hostexecutor.Executor, error) {
			return hostexecutor.NewMockExecutor(), nil
		})
		if err := registry.LoadFromConfig([]hostexecutor.ExecutorConfig{{Name: engineName, Adapter: "pool-fixture"}}); err != nil {
			t.Fatal(err)
		}
		deps.Registry = registry
	}
	svc := dispatch.NewService(deps)
	ctx := t.Context()
	out, err := svc.Dispatch(ctx, dispatch.DispatchInput{Placement: "adhoc", EnqueueInput: dispatch.EnqueueInput{TaskID: f.task, Executor: engineName}})
	if out.Observation == nil || out.Observation.Terminal.Kind != executor.TerminalReportEscalate {
		t.Fatalf("dispatch %+v %v", out, err)
	}
	rows, err := p.PendingEscalations(ctx, f.task)
	if err != nil || len(rows) != 1 {
		t.Fatal(rows, err)
	}
	task, err := f.store.GetTask(ctx, f.task)
	if err != nil {
		t.Fatal(err)
	}
	row := rows[0]
	if row.Metadata[executor.ParkEvidenceKey] == "" {
		t.Fatalf("park evidence missing: %v", row.Metadata)
	}
	request := assertProjectedRun(t, p, task, row, out.RunID)
	args, _ := json.Marshal(map[string]string{"action": "answer", "request_id": request.ID, "option": request.Options[0].Key, "note": "blue", "decided_by": "human"})
	if variant == "pool" {
		receipt, handled, err := svc.ContinueAnswer(ctx, "weft-local", request.ID, "pool", args)
		if err != nil || !handled || engine.calls != 1 {
			t.Fatalf("pool submit: %s %v %v", receipt, handled, err)
		}
		err = storage.ReadTx(ctx, f.store, func(tx storage.Store) error {
			grant, e := sqlite.ReadContinuation(ctx, tx, request.ID, "")
			if e != nil {
				return e
			}
			if grant.Binding == nil {
				return errors.New("missing successor binding")
			}
			run := executor.RunBinding{RunID: grant.Binding.RunID, Placement: "pool", PredecessorRunID: out.RunID, ProviderAdmissionKey: grant.Binding.ProviderKey}
			_, start, decision, e := service.PoolContinuation(ctx, tx, run, f.task, f.root)
			if e != nil {
				return e
			}
			if start == nil || start.Result.HeadCommit != row.Metadata["lease_head"] || decision == nil || !strings.Contains(decision.Answer, "blue") {
				return errors.New("wrong pool continuation")
			}
			run.PredecessorRunID = "other"
			if _, _, _, e = service.PoolContinuation(ctx, tx, run, f.task, f.root); e == nil {
				return errors.New("accepted wrong predecessor")
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return
	}
	if variant == "missing" {
		git("update-ref", "-d", row.Metadata["lease_branch"])
		_, handled, err := svc.ContinueAnswer(ctx, "weft-local", request.ID, "", args)
		var recovery *executor.WorkspaceResultRecoveryError
		if !handled || !errors.As(err, &recovery) || engine.calls != 1 {
			t.Fatalf("missing source: %v", err)
		}
		return
	}
	receipt, handled, err := svc.ContinueAnswer(ctx, "weft-local", request.ID, "", args)
	if err != nil || !handled || engine.calls != 2 {
		t.Fatalf("resume: %s handled=%v calls=%d err=%v", receipt, handled, engine.calls, err)
	}
	if _, _, err = svc.ContinueAnswer(ctx, "weft-local", request.ID, "", args); !errors.Is(err, dispatch.ErrAnswerConflict) || engine.calls != 2 {
		t.Fatal("duplicate answer", err)
	}
}
