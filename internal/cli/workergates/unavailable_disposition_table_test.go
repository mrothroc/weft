package workergates

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/process"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
)

type dispositionReporter struct {
	records                      []executor.GateEvaluationRecord
	completed, escalated, failed int
}

func (r *dispositionReporter) AckTask(context.Context, string) error               { return nil }
func (r *dispositionReporter) Progress(context.Context, string, int, string) error { return nil }
func (r *dispositionReporter) Complete(context.Context, string, executor.RunResult) error {
	r.completed++
	return nil
}
func (r *dispositionReporter) Fail(context.Context, string, string) error { r.failed++; return nil }
func (r *dispositionReporter) Escalate(context.Context, string, executor.EscalationEvent) error {
	r.escalated++
	return nil
}
func (r *dispositionReporter) RecordGateEvaluation(_ context.Context, record executor.GateEvaluationRecord) error {
	r.records = append(r.records, record)
	return nil
}

type dispositionEngine struct{}

func (dispositionEngine) Execute(context.Context, executor.TaskLease, *executor.Workspace) (gate.StageOutput, error) {
	return gate.StageOutput{}, nil
}

type dispositionProvisioner struct{ root string }

func (p dispositionProvisioner) Provision(context.Context, executor.ProvisionOpts) (*executor.Workspace, error) {
	return &executor.Workspace{RootDir: p.root}, nil
}
func (dispositionProvisioner) Cleanup(context.Context, *executor.Workspace) error { return nil }

type dispositionGateRunner struct{ cause error }

func (r dispositionGateRunner) RunGates(context.Context, []string, gate.StageOutput) (*gate.RunResult, error) {
	return nil, r.cause
}

func TestUnavailableDispositionRouteClassTable(t *testing.T) {
	ctx := context.Background()
	t.Log("gates.evaluate × unresolved is structurally empty: catalog routing requires GatesOwnerDeclares, which classifies unavailable")
	for _, cell := range []struct {
		route, name, code, reason string
		review, claims            bool
		class                     gate.UnavailabilityClass
	}{
		{"review.evaluate", "check", "INTERNAL_ERROR", "provider_error", true, true, gate.UnavailabilityUnavailable},
		{"review.evaluate", "absent", "INTERNAL_ERROR", "provider_error", true, false, gate.UnavailabilityUnresolved},
		{"gates.evaluate", "check", "UNKNOWN_GATE", "provider_unavailable", false, false, gate.UnavailabilityUnavailable},
	} {
		for _, policy := range process.AcceptedOnUnavailable() {
			t.Run(cell.route+"/"+string(cell.class)+"/"+policy, func(t *testing.T) {
				catalog := &catalogTransport{err: &plugin.ProtocolError{Code: cell.code}}
				var review *catalogTransport
				if cell.review {
					review = &catalogTransport{err: &plugin.ProtocolError{Code: cell.code}}
				}
				_, cause := catalogAdapter(t, catalog, review, cell.claims).RunGates(ctx, []string{cell.name}, gate.StageOutput{Data: map[string]any{}})
				if cause == nil {
					t.Fatal("adapter returned success")
				}
				requests := catalog.requests
				if review != nil {
					requests = review.requests
				}
				if len(requests) != 1 || requests[0].Component+"."+requests[0].Method != cell.route {
					t.Fatalf("route %s requests=%+v", cell.route, requests)
				}
				d, eligible, err := executor.ResolveUnavailableDisposition(ctx, cause, policy)
				if err != nil || !eligible || d.Class != cell.class || d.Reason != cell.reason {
					t.Fatalf("class %s: disposition=%+v eligible=%v err=%v", cell.class, d, eligible, err)
				}
				expected := executor.GateEvaluationRecord{Passed: true}
				expected.MarkUnavailable(d, cause)
				reporter := &dispositionReporter{}
				runner := worker.NewWorkflowRunner(reporter, func(string) (executor.RuntimeEngine, error) { return dispositionEngine{}, nil }, dispositionProvisioner{root: t.TempDir()}, dispositionGateRunner{cause: cause})
				yaml := fmt.Sprintf(`process: {name: disposition}
initial: working
states:
 - {name: working, executor_action: execute}
 - {name: checked, terminal: true, terminal_kind: success}
transitions:
 - {from: working, to: [checked]}
gate_bindings:
 - transition: {from: working, to: checked}
   gate: %s
   on_unavailable: %s
`, cell.name, policy)
				runErr := runner.RunWorkflow(ctx, &executor.TaskLease{TaskID: "task", LeaseToken: "lease", TaskSpec: []byte("{}"), Workflow: &executor.WorkflowSpec{ProcessYAML: yaml}})
				wantAction := policy
				if policy == "allow_if_unresolved" {
					wantAction = "escalate"
					if cell.class == gate.UnavailabilityUnresolved {
						wantAction = "pass"
					}
				}
				var handled *executor.HandledRunError
				if wantAction == "escalate" {
					if !errors.As(runErr, &handled) || handled.Reason != "workflow escalated" {
						t.Fatalf("action escalate: err=%v, want HandledRunError reason workflow escalated", runErr)
					}
				} else if wantAction == "pass" {
					if !errors.As(runErr, &handled) || handled.Reason != executor.EscalationReasonNoEvaluatedGatePass {
						t.Fatalf("waiver-only run should escalate for zero evidence: %v", runErr)
					}
				} else if runErr == nil || errors.As(runErr, &handled) {
					t.Fatalf("action %s: err=%v", wantAction, runErr)
				}
				if len(reporter.records) != 1 {
					t.Fatalf("records=%+v", reporter.records)
				}
				actual := reporter.records[0]
				if actual.Outcome != expected.Outcome || actual.PolicyAction != expected.PolicyAction || actual.UnavailabilityClass != expected.UnavailabilityClass || actual.UnavailableReason != expected.UnavailableReason || actual.Passed || expected.Passed || actual.PolicyAction != wantAction {
					t.Fatalf("class %s: shared=%+v workflow=%+v want action=%s", cell.class, expected, actual, wantAction)
				}
				if reporter.failed != 0 || reporter.completed != 0 || reporter.escalated != boolCount(wantAction != "fail") {
					t.Fatalf("action %s: reporter=%+v", wantAction, reporter)
				}
				t.Logf("%s | %s | %s | %s | %s | %s", cell.route, cell.class, policy, actual.Outcome, actual.PolicyAction, actual.UnavailableReason)
			})
		}
	}
}
func boolCount(v bool) int {
	if v {
		return 1
	}
	return 0
}

func TestUnavailableDispositionCatalogCannotBeUnresolved(t *testing.T) {
	// Exhaust the fake's name membership, review presence and review claim axes.
	for _, name := range []string{"check", "absent"} {
		for _, present := range []bool{false, true} {
			for _, claims := range []bool{false, true} {
				catalog := &catalogTransport{err: &plugin.ProtocolError{Code: "INTERNAL_ERROR"}}
				var review *catalogTransport
				if present {
					review = &catalogTransport{err: &plugin.ProtocolError{Code: "INTERNAL_ERROR"}}
				}
				_, cause := catalogAdapter(t, catalog, review, claims).RunGates(context.Background(), []string{name}, gate.StageOutput{Data: map[string]any{}})
				d, ok, err := executor.ResolveUnavailableDisposition(context.Background(), cause, "")
				if err != nil || !ok {
					t.Fatalf("name=%s review=%v claims=%v cause=%v", name, present, claims, cause)
				}
				if len(catalog.requests) > 0 && d.Class != gate.UnavailabilityUnavailable {
					t.Fatalf("gates.evaluate × unresolved must be empty: name=%s review=%v claims=%v class=%s", name, present, claims, d.Class)
				}
			}
		}
	}
}
