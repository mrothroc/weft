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
