package workergates

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
)

const adjacentDeclaration = "<weft-no-change>\n{\"version\":1,\"reason\":\"unchanged\",\"checks\":[{\"name\":\"test\",\"result\":\"pass\"}]}\n</weft-no-change>\n"

type routeFixture struct {
	dispositionReporter
	catalog, review catalogTransport
	specs           []string
	localCalls      int
	submit          bool
	gateName        string
}

func (f *routeFixture) Execute(_ context.Context, l executor.TaskLease, _ *executor.Workspace) (gate.StageOutput, error) {
	f.specs = append(f.specs, string(l.TaskSpec))
	n := len(f.specs)
	result := json.RawMessage(`{"passed":false,"gate_name":"check","violations":[{"type":"finding","description":"fix this","severity":"HIGH"}]}`)
	if n > 1 {
		result = json.RawMessage(`{"passed":true,"gate_name":"check","violations":[]}`)
	}
	if f.submit && n == 2 && len(f.review.requests) == 1 {
		result = json.RawMessage(fmt.Sprintf(`{"passed":true,"gate_name":"check","violations":[],"dispute_acknowledgements":[{"dispute_id":"%s/1","reviewed_head":"head","resolution":"withdrawn","reason":"verified"}]}`, f.records[0].EvaluationID))
	}
	if f.gateName == "absent" {
		result = json.RawMessage(strings.ReplaceAll(string(result), `"check"`, `"absent"`))
	}
	f.catalog.response = &plugin.Response{Result: result}
	f.review.response = f.catalog.response
	output := "revision\n"
	if f.submit && n == 2 {
		output += fmt.Sprintf("<weft-gate-disputes>\n"+`{"version":1,"disputes":[{"finding_ref":"%s/1","claim":"Already checked","evidence":[{"path":"a.go","line":1}]}]}`+"\n</weft-gate-disputes>\n", f.records[0].EvaluationID) + adjacentDeclaration
	}
	return gate.StageOutput{Data: output}, nil
}

func (f *routeFixture) RunLocal(ctx context.Context, name string, out gate.StageOutput) (*gate.GateResult, error) {
	f.localCalls++
	if f.submit && f.localCalls == 2 {
		if executor.GateDisputeDispatchFromContext(ctx, name) != nil {
			return nil, fmt.Errorf("unexpected dispute dispatch")
		}
		if out.Data.(worker.WorkflowGateInput).Artifact != "revision\n"+adjacentDeclaration {
			return nil, fmt.Errorf("unexpected artifact %v", out.Data)
		}
	}
	gr := &gate.GateResult{GateName: name, Passed: f.localCalls > 1}
	if !gr.Passed {
		gr.Violations = []gate.Violation{{Description: "fix this", Severity: "HIGH"}}
	}
	return gr, nil
}

func (f *routeFixture) run(t *testing.T, route, provider, spec string) error {
	t.Helper()
	adapter := catalogAdapter(t, &f.catalog, &f.review, route != "gates")
	if route == "local" {
		adapter.RegisterLocalGateWithProvider("check", provider, f)
	}
	runner := worker.NewWorkflowRunner(f, func(string) (executor.RuntimeEngine, error) { return f, nil }, dispositionProvisioner{root: t.TempDir()}, adapter)
	lease := executor.TaskLease{TaskID: "task", LeaseToken: "lease", TaskSpec: []byte(spec), Workflow: &executor.WorkflowSpec{ProcessYAML: `
process: {name: fixture}
initial: work
states:
  - {name: work, executor_action: implement}
  - {name: done, terminal: true, terminal_kind: success}
transitions:
  - {from: work, to: [done]}
gate_bindings:
  - {transition: {from: work, to: done}, gate: check, auto: false}
gates: {check: {}}
`}}
	lease.Contract.RevisionBudget = 2
	if route == "fallback" {
		f.gateName = "absent"
		lease.Workflow.ProcessYAML = strings.ReplaceAll(lease.Workflow.ProcessYAML, "check", "absent")
	}
	return runner.RunWorkflow(t.Context(), &lease)
}

func TestWorkflowDisputeInvitationByRoute(t *testing.T) {
	for _, route := range []string{"local", "gates", "review", "fallback"} {
		for _, spec := range []string{"{}", "plain"} {
			t.Run(route+"/"+spec, func(t *testing.T) {
				f := &routeFixture{}
				if err := f.run(t, route, "judge", spec); err != nil || len(f.specs) != 2 || len(f.records) != 2 {
					t.Fatalf("run: %v records=%+v", err, f.records)
				}
				if map[string]int{"local": f.localCalls, "gates": len(f.catalog.requests), "review": len(f.review.requests), "fallback": len(f.review.requests)}[route] != 2 {
					t.Fatal("wrong route")
				}
				supports := route == "review" || route == "fallback"
				prompt := f.specs[1]
				if spec == "{}" {
					var s struct {
						Revision struct {
							Instructions string
							Findings     []struct {
								Ref string `json:"finding_ref"`
							}
						}
					}
					if err := json.Unmarshal([]byte(prompt), &s); err != nil {
						t.Fatal(err)
					}
					prompt = s.Revision.Instructions
					want := ""
					if supports {
						want = f.records[0].EvaluationID + "/1"
					}
					if len(s.Revision.Findings) != 1 || s.Revision.Findings[0].Ref != want {
						t.Errorf("unexpected references %+v", s.Revision.Findings)
					}
				}
				if f.records[1].DisputeDiagnostic != nil {
					t.Fatal("diagnostic without submission")
				}
				if !strings.Contains(prompt, "fix this") {
					t.Fatal("missing finding")
				}
				for _, part := range []string{"You may dispute a finding", "<weft-gate-disputes>", "Submit at most four disputes"} {
					if strings.Contains(prompt, part) != supports {
						t.Errorf("incorrect invitation %q", part)
					}
				}
			})
		}
	}
}

func TestWorkflowLocalDisputeRefused(t *testing.T) {
	for _, provider := range []string{"", "judge"} {
		f := &routeFixture{submit: true}
		err := f.run(t, "local", provider, "{}")
		f.checkRefusal(t, err, "local", provider)
		if f.localCalls != 2 || len(f.review.requests)+len(f.catalog.requests) != 0 {
			t.Fatal("local override bypassed")
		}
	}
}

func TestWorkflowCatalogDisputeRefused(t *testing.T) {
	f := &routeFixture{submit: true}
	err := f.run(t, "gates", "", "{}")
	f.checkRefusal(t, err, "gates", "catalog")
	if len(f.catalog.requests) != 2 || len(f.review.requests) != 0 {
		t.Fatal("wrong route")
	}
	var params map[string]string
	if err := json.Unmarshal(f.catalog.requests[1].Params, &params); err != nil || len(params) != 2 || params["gate_name"] != "check" {
		t.Fatalf("catalog parameters %v %v", params, err)
	}
	var input worker.WorkflowGateInput
	if err := json.Unmarshal([]byte(params["evidence_json"]), &input); err != nil || input.Artifact != "revision\n"+adjacentDeclaration {
		t.Fatalf("catalog evidence %v %v", input, err)
	}
}

func (f *routeFixture) checkRefusal(t *testing.T, err error, route, provider string) {
	t.Helper()
	if len(f.records) != 2 || len(f.specs) != 2 || f.records[0].Outcome != "rejected" {
		t.Fatalf("run %v records=%+v", err, f.records)
	}
	row := f.records[1]
	want := executor.GateDisputeDiagnostic{Code: "DISPUTE_ROUTE_UNSUPPORTED", Message: "The " + route + " route cannot evaluate disputes. Address the finding and rerun the gate.", GateName: "check", ProviderID: provider, EvaluationID: f.records[0].EvaluationID}
	if err != nil || f.completed != 1 || f.failed+f.escalated != 0 || !row.Passed || row.Outcome != "passed" || row.PolicyAction != "none" || row.ErrorClass != "" || len(row.Disputes) != 0 || row.DisputeDiagnostic == nil || *row.DisputeDiagnostic != want {
		t.Fatalf("run %v completed=%d escalated=%d audit=%+v diagnostic=%+v", err, f.completed, f.escalated, row, row.DisputeDiagnostic)
	}
}

func TestWorkflowReviewDisputeDelivered(t *testing.T) {
	f := &routeFixture{submit: true}
	if err := f.run(t, "review", "", "{}"); err != nil || f.completed != 1 || len(f.review.requests) != 2 || len(f.records) != 2 {
		t.Fatalf("run %v records=%+v", err, f.records)
	}
	var req struct {
		Disputes []executor.GateDispute `json:"disputes"`
	}
	if err := json.Unmarshal(f.review.requests[1].Params, &req); err != nil || len(req.Disputes) != 1 || req.Disputes[0].FindingRef != f.records[0].EvaluationID+"/1" {
		t.Fatalf("review request %s: %v", f.review.requests[1].Params, err)
	}
	row := f.records[1]
	if row.Provider != "judge" || row.DisputeDiagnostic != nil || len(row.Disputes) != 1 || row.Disputes[0].Delivery != "sent" || row.Disputes[0].EvaluationStatus != "withdrawn" {
		t.Fatalf("review audit %+v", row)
	}
}

func TestAdmittedReviewDisputeCannotChangeRoute(t *testing.T) {
	for _, local := range []bool{false, true} {
		f := &routeFixture{}
		adapter := catalogAdapter(t, &f.catalog, nil, false)
		if local {
			adapter.RegisterLocalGate("check", f)
		}
		ctx := executor.WithGateDisputeDispatch(t.Context(), &executor.GateDisputeDispatch{GateName: "check", Disputes: []executor.GateDispute{{FindingRef: "source/1"}}})
		_, err := adapter.RunGates(ctx, []string{"check"}, gate.StageOutput{Data: worker.WorkflowGateInput{}})
		if !plugin.IsDaemonRestartRequired(err) || len(f.catalog.requests)+f.localCalls != 0 {
			t.Fatalf("local=%t changed route: %v", local, err)
		}
	}
}
