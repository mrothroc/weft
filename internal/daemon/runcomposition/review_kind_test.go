//go:build unix

package runcomposition_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/plugin"
)

func TestPoolWorkflowSendsReviewKind(t *testing.T) {
	stock, err := os.ReadFile(filepath.Join("..", "..", "..", "sdlc-contract", "workflows", "software-engineering.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	const autoWorkflow = `process: {name: auto-review-fixture}
initial: ready
states:
 - {name: ready}
 - {name: done, terminal: true, terminal_kind: success}
transitions:
 - {from: ready, to: [done]}
gate_bindings:
 - {transition: {from: ready, to: done}, gate: design_review, auto: true}
`
	for _, tc := range []struct {
		name, process, yaml, start, target, gate string
		catalog                                  []string
	}{
		{"work_gate", "software-engineering", string(stock), "in_progress", "verified", "code_review", []string{"verification", "acceptance_check"}},
		{"auto_gate", "auto-review-fixture", autoWorkflow, "ready", "done", "design_review", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workflow := executor.WorkflowSpec{ProcessName: tc.process, ProcessYAML: tc.yaml, StartState: tc.start, TargetState: tc.target}
			assertPoolWorkflowReviewKind(t, workflow, tc.gate, tc.catalog)
		})
	}
}

type reviewWorkflowSource struct {
	retryWorkflowSource
	completed bool
	failure   string
}

func (s *reviewWorkflowSource) Complete(context.Context, string, executor.RunResult) error {
	s.completed = true
	return nil
}

func (s *reviewWorkflowSource) Fail(_ context.Context, _ string, reason string) error {
	s.failure = reason
	return nil
}

func assertPoolWorkflowReviewKind(t *testing.T, workflow executor.WorkflowSpec, gateName string, catalog []string) {
	t.Helper()
	contract := filepath.Join("..", "..", "..", "sdlc-contract")
	profile, err := os.ReadFile(filepath.Join(contract, "review-kind-profile.json"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest([]byte(`{
		"name":"workflow-review-fixture","version":"1","transport":"stdio","binary":"fixture",
		"components":{"review":{"enabled":true,"handles_gate_types":["code_review","design_review"],
			"config":{"review_kind_by_type":` + string(profile) + `}}, "gates":{"enabled":true}},
		"bundle":{"gates":[{"name":"verification"},{"name":"acceptance_check"}]}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	transport := plugin.NewEmbeddedTransport()
	var catalogNames []string
	var captured []map[string]json.RawMessage
	for _, component := range []string{"gates", "review"} {
		if err := transport.RegisterHandler(component, "evaluate", func(_ context.Context, raw json.RawMessage) (json.RawMessage, error) {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return nil, err
			}
			if component == "review" {
				captured = append(captured, fields)
			} else {
				var name string
				if err := json.Unmarshal(fields["gate_name"], &name); err != nil {
					return nil, err
				}
				catalogNames = append(catalogNames, name)
				if _, present := fields["review_kind"]; present {
					t.Error("catalog gate frame included review_kind")
				}
			}
			return json.Marshal(map[string]any{"passed": true, "gate_name": fields["gate_name"], "violations": []any{}})
		}); err != nil {
			t.Fatal(err)
		}
	}
	manager := plugin.NewPluginManager()
	t.Cleanup(func() { _ = manager.Close() })
	manager.LoadEmbeddedWithTransport(manifest, transport)
	caps := runcomposition.NewCapabilities(plugin.NewComponentRouter(manager))
	caps.ProcessObserverFactory = nil // The fake engine starts no subprocesses.

	lease := retryWorkflowLease()
	lease.Workflow = &workflow
	lease.ExecutionID = "fixture-execution"
	lease.LeaseToken = "private-test-lease-token"
	lease.LeaseGeneration = "fixture-generation"
	lease.LeaseTimeout = time.Minute
	lease.Run = executor.RunBinding{
		RunID: "fixture-run", Attempt: 1, DispatchedAt: time.Now().UTC(), Placement: "pool",
		Lease: executor.LeaseRef{Token: lease.LeaseToken, Generation: lease.LeaseGeneration},
	}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	leaser := &retryWorkflowLeaser{lease: &lease, stop: stop}
	source := &reviewWorkflowSource{}
	engine := &retryWorkflowEngine{}
	root := t.TempDir()
	loop := worker.NewWorkerLoop(leaser, source, leaser, func(string) (executor.RuntimeEngine, error) { return engine, nil },
		&executionProvisioner{root: root}, caps.GateRunner(), worker.WorkerIdentity{WorkerID: "review-fixture"},
		1, time.Millisecond, time.Millisecond)
	caps.ConfigurePool(loop)
	if err := loop.Run(ctx); err != nil || ctx.Err() != context.Canceled {
		t.Fatalf("pool worker did not finish its only lease: %v, context=%v", err, ctx.Err())
	}
	if !slices.Equal(catalogNames, catalog) {
		t.Fatalf("catalog gate sequence = %v, want %v, run failure=%q", catalogNames, catalog, source.failure)
	}
	if len(captured) != 1 {
		t.Fatalf("expected one routed %s with review_kind=change, got %d frames, run failure=%q, evaluations=%+v", gateName, len(captured), source.failure, source.evaluations)
	}
	request := captured[0]
	identity, err := json.Marshal(gateName)
	if err != nil || string(request["gate_name"]) != string(identity) || string(request["type"]) != string(identity) || string(request["review_kind"]) != `"change"` {
		t.Fatalf("workflow review_kind or gate identity missing from frame: %v", request)
	}
	var evidence worker.WorkflowGateInput
	if err := json.Unmarshal(request["project_data"], &evidence); err != nil || evidence.Root != root || evidence.TaskID != lease.TaskID {
		t.Fatalf("workflow evidence = %+v, error=%v", evidence, err)
	}
	if !source.completed {
		t.Fatalf("workflow did not complete after review: failure=%q, escalations=%+v", source.failure, source.escalations)
	}
}
