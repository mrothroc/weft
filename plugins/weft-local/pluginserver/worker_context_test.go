package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/transition"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/plugins/weft-local/internal/gatecatalog"
	designgate "wefthq.dev/weft/plugins/weft-local/internal/gates/design"
)

type contextTransport struct{ calls int }

func (tr *contextTransport) Send(context.Context, *plugin.Request) (*plugin.Response, error) {
	tr.calls++
	return nil, errors.New("unexpected gate RPC")
}

func (*contextTransport) Listen(context.Context) <-chan plugin.Message {
	c := make(chan plugin.Message)
	close(c)
	return c
}

func (*contextTransport) Close() error { return nil }

type contextProvisioner struct{ root string }

func (p contextProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.root}, nil
}

func (contextProvisioner) Cleanup(context.Context, *executor.Workspace) error { return nil }

func contextWorkflow(name string) string {
	return fmt.Sprintf(`process: {name: fixture}
initial: active
states:
 - {name: active, executor_action: execute}
 - {name: review}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: active, to: [review, done]}
 - {from: review, to: [done]}
gates: {%s: {}}
gate_bindings:
 - {transition: {from: review, to: done}, gate: %s}
`, name, name)
}

func TestCatalogWorkerContextLoad(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m, err := plugin.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{gatecatalog.ScriptRunner, gatecatalog.StochasticEvidence, gatecatalog.PlanStructure, gatecatalog.DesignCompleteness} {
		t.Run(name, func(t *testing.T) {
			tr := &contextTransport{}
			pm := plugin.NewPluginManager()
			pm.InsertTestPlugin(m.Name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: m, Source: plugin.SourceBundled, Dir: "/fixture/provider"}, Transport: tr, State: plugin.StateActive, ActiveComps: map[string]bool{"gates": true}})
			caps := runcomposition.NewCapabilities(plugin.NewComponentRouter(pm))
			calls := 0
			runner := caps.Workflow(nil, func(string) (executor.RuntimeEngine, error) { calls++; return nil, errors.New("engine created") }, contextProvisioner{t.TempDir()})
			lease := executor.TaskLease{TaskID: "fixture", LeaseToken: "lease", Workflow: &executor.WorkflowSpec{ProcessYAML: contextWorkflow(name), StartState: "active", TargetState: "done"}}
			err := runner.RunWorkflow(t.Context(), &lease)
			for _, want := range []string{"worker_context_unsupported", name, "review", "done", m.Name, "worker", "move the binding"} {
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("missing %q in load refusal: %v", want, err)
				}
			}
			if calls != 0 || tr.calls != 0 {
				t.Fatalf("load admitted work: engine=%d RPC=%d", calls, tr.calls)
			}
			// Identical bytes, but this non-work manual edge is outside worker evaluations.
			definition, parseErr := process.ParseAndValidate([]byte(lease.Workflow.ProcessYAML), "fixture")
			if parseErr != nil {
				t.Fatal(parseErr)
			}
			if err := worker.ValidateWorkerGateContext(t.Context(), definition, "review", "done", executor.ExecutionLegacy, nil, caps.GateContexts); err != nil {
				t.Fatalf("excluded binding vetoed worker load: %v", err)
			}

		})
	}
}

func TestCatalogNonWorkerContext(t *testing.T) {
	for _, name := range []string{gatecatalog.ScriptRunner, gatecatalog.StochasticEvidence, gatecatalog.PlanStructure, gatecatalog.DesignCompleteness} {
		t.Run(name, func(t *testing.T) {
			def, err := process.ParseAndValidate([]byte(contextWorkflow(name)), "fixture")
			if err != nil {
				t.Fatal(err)
			}
			evidence := map[string]any{"evidence": "caller supplied evidence"}
			for _, s := range designgate.RequiredSections {
				evidence[s] = strings.Repeat("content ", 4)
			}
			if name == gatecatalog.ScriptRunner {
				root := t.TempDir()
				t.Setenv(gateScriptRootEnv, root)
				path := filepath.Join(root, "check")
				if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
					t.Fatal(err)
				}
				evidence = map[string]any{"script_path": path}
			}
			raw, err := json.Marshal(evidence)
			if err != nil {
				t.Fatal(err)
			}
			if err := validateGateEvidence(name, raw); err != nil {
				t.Fatal(err)
			}
			params, _ := json.Marshal(gateEvaluateParams{GateName: name, EvidenceJSON: string(raw)})
			protocolResult, err := evaluateGate(t.Context(), localGateRegistry, params)
			if err != nil {
				t.Fatal(err)
			}
			var evaluated struct {
				Passed bool `json:"passed"`
			}
			if err := json.Unmarshal(protocolResult, &evaluated); err != nil || !evaluated.Passed {
				t.Fatalf("direct protocol result=%s err=%v", protocolResult, err)
			}

			calls := 0
			handlers := map[string]transition.GateFunc{name: func(ctx context.Context, out gate.StageOutput) (gate.GateResult, error) {
				calls++
				return localGateRegistry[name].Check(ctx, out)
			}}
			result, err := transition.Run(t.Context(), def, "review", "done", gate.StageOutput{Data: json.RawMessage(raw)}, handlers)
			if err != nil || !result.Accepted || calls != 1 {
				t.Fatalf("non-worker result=%+v calls=%d err=%v", result, calls, err)
			}
		})
	}
}

type bindingTransport struct {
	contextTransport
	registry *Registry
}

func (tr *bindingTransport) Send(ctx context.Context, req *plugin.Request) (*plugin.Response, error) {
	tr.calls++
	raw, err := tr.registry.HandleRequest(ctx, "binding", req.Component, req.Method, req.Params)
	return &plugin.Response{Result: raw}, err
}

func TestCatalogConfiguredWorkerLoad(t *testing.T) {
	r, project, path := bindingRegistry(t)
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	m, err := plugin.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	tr := &bindingTransport{registry: r}
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin(m.Name, &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: m, Source: plugin.SourceBundled, Dir: "/fixture/provider"}, Transport: tr, State: plugin.StateActive, ActiveComps: map[string]bool{"gates": true}})
	caps := runcomposition.NewCapabilities(plugin.NewComponentRouter(pm))
	yaml := strings.Replace(contextWorkflow("script_runner"), "gate: script_runner}", "gate: script_runner, script_path: check}", 1)
	def, err := process.ParseAndValidate([]byte(yaml), "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if err := worker.ValidateWorkerGateContext(t.Context(), def, "review", "done", executor.ExecutionLegacy, nil, caps.GateContexts); err != nil || tr.calls != 0 {
		t.Fatalf("excluded: %v calls=%d", err, tr.calls)
	}
	if err := worker.ValidateWorkerGateContext(t.Context(), def, "active", "done", executor.ExecutionLegacy, nil, caps.GateContexts); err != nil || tr.calls != 1 {
		t.Fatalf("configured: %v calls=%d", err, tr.calls)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	runner := caps.Workflow(nil, func(string) (executor.RuntimeEngine, error) { t.Fatal("created engine"); return nil, nil }, contextProvisioner{t.TempDir()})
	lease := executor.TaskLease{TaskID: "fixture", LeaseToken: "lease", Workflow: &executor.WorkflowSpec{ProcessYAML: yaml, StartState: "active", TargetState: "done"}}
	if err := runner.RunWorkflow(t.Context(), &lease); err == nil || !strings.Contains(err.Error(), "gate_bindings[0]") || tr.calls != 2 {
		t.Fatalf("worker load: %v calls=%d", err, tr.calls)
	}
	// Exercise the same composition as both placements with a local registry
	// transport, so this also covers hosts without a native worker census.
	for _, placement := range []string{"pool", "adhoc"} {
		for _, high := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/high=%t", placement, high), func(t *testing.T) {
				body := "#!/bin/sh\nset -eu\ntest -f \"$WEFT_GATE_WORKSPACE/answer\"\n"
				if high {
					body += "echo '{\"severity\":\"HIGH\",\"message\":\"unchecked error\"}'\n"
				}
				if err := os.WriteFile(path, []byte(body), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(path, 0700); err != nil {
					t.Fatal(err)
				}
				report := &bindingReporter{}
				runner := caps.Workflow(report, func(string) (executor.RuntimeEngine, error) { return bindingEngine{}, nil }, contextProvisioner{project})
				run := lease
				run.Run = executor.RunBinding{RunID: uuid.NewString(), Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: placement, Lease: executor.LeaseRef{Token: run.LeaseToken, Generation: "1"}}
				run.LeaseGeneration = "1"
				run.TaskSpec = []byte("{}")
				run.RequiredEngine = "fixture"
				err := runner.RunWorkflow(t.Context(), &run)
				var handled *executor.HandledRunError
				if high && !errors.As(err, &handled) || !high && err != nil || len(report.rows) == 0 || report.done == high {
					t.Fatalf("done=%v audit=%+v err=%v", report.done, report.rows, err)
				}
				for _, row := range report.rows {
					if row.FromState != "review" || row.ToState != "done" || row.Provider != m.Name || row.GateName != "script_runner" || row.Passed == high {
						t.Fatalf("unexpected audit %+v", row)
					}
					if high && (row.Outcome != "rejected" || len(row.Violations) != 1 || row.Violations[0].Type != "script_finding" || row.Violations[0].Description != "unchecked error" || row.Violations[0].Severity != "HIGH") {
						t.Fatalf("unexpected finding %+v", row)
					}
				}
			})
		}
	}
}

type bindingEngine struct{}

func (bindingEngine) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{Data: "answer"}, os.WriteFile(filepath.Join(ws.RootDir, "answer"), []byte("ok"), 0600)
}

type bindingReporter struct {
	pruneTaskSource
	done bool
	rows []executor.GateEvaluationRecord
}

func (r *bindingReporter) EnterWorkflowState(_ context.Context, _, _, state string) error {
	r.done = state == "done"
	return nil
}

func (r *bindingReporter) RecordGateEvaluation(_ context.Context, row executor.GateEvaluationRecord) error {
	r.rows = append(r.rows, row)
	return nil
}
