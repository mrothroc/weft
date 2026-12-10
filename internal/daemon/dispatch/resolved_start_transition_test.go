package dispatch

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/worker"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/process"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

const resumedWorkflow = `process: {name: fixture}
initial: first
states:
 - {name: first, executor_action: implement}
 - {name: resumed, executor_action: implement}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: first, to: [resumed]}
 - {from: resumed, to: [done]}
`

type resumedPolicy struct{ DispatchLifecycle }

func (resumedPolicy) Get(context.Context, string) (*DispatchTask, error) {
	return &DispatchTask{ID: "task", Status: "opaque"}, nil
}
func (resumedPolicy) ProjectProcessNameForTask(context.Context, string) (string, error) {
	return "fixture", nil
}
func (resumedPolicy) ResolveWorkflowStartState(context.Context, WorkflowStartStateRequest) (WorkflowStartStateAnswer, error) {
	return WorkflowStartStateAnswer{StartState: "resumed", ProcessName: "fixture", Source: "status"}, nil
}

type unusedFixtureGates struct{}

func (unusedFixtureGates) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return nil, errors.New("execution not expected")
}

type resumedCapabilities struct{}

func (resumedCapabilities) GateRunner() executor.GateRunnerIface { return unusedFixtureGates{} }
func (resumedCapabilities) PromptExtractor() worker.PromptContextExtractor {
	return worker.DefaultPromptContextExtractor()
}
func (c resumedCapabilities) Workflow(source executor.TaskSource, factory worker.EngineFactory, provisioner executor.Provisioner) *worker.WorkflowRunner {
	w := worker.NewWorkflowRunner(source, factory, provisioner, c.GateRunner())
	w.SetPromptContextExtractor(c.PromptExtractor())
	return w
}

func prepareResumedAdhoc(t *testing.T) *PreparedDispatch {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := process.NewProcessResolver(t.Context(), root, process.NewProcessProviderFromMap(map[string][]byte{"fixture": []byte(resumedWorkflow)}))
	if err != nil {
		t.Fatal(err)
	}
	policy := resumedPolicy{}
	svc := NewService(Deps{ProjectRoot: root, ProcessResolver: resolver, Hydration: &DispatchDeps{Lifecycle: policy, Hydrator: iexecutor.NewMapHydrator()}, WorkflowStartStateResolver: policy, PrerequisitePolicy: func(context.Context, DispatchTask, bool) (PrerequisiteResult, error) {
		return PrerequisiteResult{MayBegin: true}, nil
	}, Adhoc: &AdhocDeps{RuntimeInputs: runtimepath.Capture(), Capabilities: resumedCapabilities{}, EngineFactory: func(string) (executor.RuntimeEngine, error) {
		t.Fatal("preparation ran an engine")
		return nil, errors.New("execution not expected")
	}, TaskOwner: "fixture", TaskCall: func(_ context.Context, method string, _ json.RawMessage) (json.RawMessage, error) {
		if method != daemonproto.MethodTaskAdhocContract {
			t.Fatalf("unexpected policy call %s", method)
		}
		return json.Marshal(daemonproto.NewAdhocContractResult(daemonproto.AdhocAttachmentScope{Audience: "fixture", ProviderNamespace: "namespace", StoreID: "fixture-store", ProviderPartition: "partition", SourceRoot: root}, strings.Repeat("A", 43)))
	}}})
	p, err := svc.PrepareDispatch(t.Context(), DispatchInput{Placement: "adhoc", EnqueueInput: EnqueueInput{TaskID: "task", Executor: "fixture"}}, ConfigSnapshot{})
	if err != nil {
		t.Fatal(err)
	}
	if p.workflow.StartState != "resumed" {
		t.Fatalf("start=%s", p.workflow.StartState)
	}
	return p
}
func TestAdhocResolvedStartFirstTransition(t *testing.T) {
	p := prepareResumedAdhoc(t)
	// Both authority and task-policy reporters use this admitted predicate.
	if !p.transition("", "resumed") {
		t.Fatal("plugin-resolved first transition refused")
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				if !p.transition("", "resumed") || p.transition("", "first") || !p.transition("resumed", "done") {
					t.Error("frozen start predicate changed")
				}
			}
		}()
	}
	wg.Wait()
}
func TestAdhocResolvedStartIllegalFirstTransition(t *testing.T) {
	p := prepareResumedAdhoc(t)
	// A valid state is still illegal as an entry when it is not the admitted start.
	if p.transition("", "done") {
		t.Fatal("illegal first transition accepted")
	}
}
