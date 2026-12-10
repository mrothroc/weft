package workergates

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sort"
	"testing"

	coregate "wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/plugin"
)

type catalogTransport struct {
	requests []*plugin.Request
	response *plugin.Response
	err      error
}

func (c *catalogTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	c.requests = append(c.requests, req)
	return c.response, c.err
}
func (c *catalogTransport) Listen(context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}
func (c *catalogTransport) Close() error { return nil }

func catalogAdapter(t *testing.T, tr *catalogTransport, review *catalogTransport, claims bool) *PluginGateRunnerAdapter {
	t.Helper()
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("catalog", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{Manifest: &plugin.Manifest{Name: "catalog", Bundle: &plugin.Bundle{Gates: []plugin.BundleGate{{Name: "check"}}}}, Source: plugin.SourceProject},
		Transport:  tr, State: plugin.StateActive, ActiveComps: map[string]bool{"gates": true},
	})
	if review != nil {
		var m plugin.Manifest
		names := `[]`
		if claims {
			names = `["check"]`
		}
		// A selector can have a wire rule while remaining outside the inventory.
		if err := json.Unmarshal([]byte(`{"name":"judge","components":{"review":{"enabled":true,"handles_gate_types":`+names+`,"config":{"review_kind_by_type":{"check":["fixture-kind"],"absent":["fixture-kind"]}}}}}`), &m); err != nil {
			t.Fatal(err)
		}
		pm.InsertTestPlugin("judge", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Manifest: &m, Source: plugin.SourceProject}, Transport: review, State: plugin.StateActive, ActiveComps: map[string]bool{"review": true}})
	}
	return NewPluginGateRunnerAdapter(plugin.NewProcessGateRouter(plugin.NewComponentRouter(pm)))
}

func TestCatalogGateRoute(t *testing.T) {
	input := coreworker.WorkflowGateInput{Root: "/workspace", TaskID: "42", Title: "title", Description: "description", Acceptance: "criteria"}
	for _, passed := range []bool{true, false} {
		raw, _ := json.Marshal(map[string]any{"passed": passed, "gate_name": "check", "reason": "catalog verdict", "violations": []any{map[string]any{"type": "finding", "description": "detail", "severity": "HIGH"}}})
		tr := &catalogTransport{response: &plugin.Response{Result: raw}}
		got, err := catalogAdapter(t, tr, nil, false).RunGates(context.Background(), []string{"check"}, coregate.StageOutput{Data: input})
		if err != nil {
			t.Fatal(err)
		}
		if got.Reason != "catalog verdict" || got.Accepted != passed || len(got.Results) != 1 || got.Results[0].Reason != "catalog verdict" || got.Results[0].GateName != "check" || got.Results[0].Passed != passed || len(got.Violations) != 1 || got.Violations[0].Description != "detail" {
			t.Fatalf("result=%+v", got)
		}
		if len(tr.requests) != 1 || tr.requests[0].Component != "gates" || tr.requests[0].Method != "evaluate" {
			t.Fatalf("requests=%+v", tr.requests)
		}
		var params map[string]string
		if err := json.Unmarshal(tr.requests[0].Params, &params); err != nil {
			t.Fatal(err)
		}
		if len(params) != 2 || params["gate_name"] != "check" {
			t.Fatalf("params=%v", params)
		}
		var decoded coreworker.WorkflowGateInput
		if err := json.Unmarshal([]byte(params["evidence_json"]), &decoded); err != nil || decoded != input {
			t.Fatalf("input=%+v err=%v", decoded, err)
		}
		var fields map[string]any
		_ = json.Unmarshal([]byte(params["evidence_json"]), &fields)
		var keys []string
		for key := range fields {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if !reflect.DeepEqual(keys, []string{"acceptance", "description", "root", "task_id", "title"}) {
			t.Fatalf("fields=%v", keys)
		}
	}
}

func TestCatalogGateFailures(t *testing.T) {
	for _, tc := range []struct {
		name    string
		pe      *plugin.ProtocolError
		reason  string
		unknown bool
	}{
		{"unknown-detail", &plugin.ProtocolError{Code: "INVALID_PARAMS", Details: map[string]any{"error_kind": "gate_not_found", "available_gates": []any{"other"}}}, "provider_unavailable", true},
		{"unknown-code", &plugin.ProtocolError{Code: "UNKNOWN_GATE"}, "provider_unavailable", true},
		{"crash", &plugin.ProtocolError{Code: "PLUGIN_CRASHED"}, "plugin_disconnected", false},
		{"malformed", &plugin.ProtocolError{Code: "INVALID_PARAMS", Details: map[string]any{"error_kind": "malformed_evidence"}}, "", false},
		{"method", &plugin.ProtocolError{Code: "METHOD_NOT_FOUND"}, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, thrown := range []bool{false, true} {
				tr := &catalogTransport{response: &plugin.Response{Error: tc.pe}}
				if thrown {
					tr.err = tc.pe
				}
				_, err := catalogAdapter(t, tr, nil, false).RunGates(context.Background(), []string{"check"}, coregate.StageOutput{Data: map[string]any{}})
				if err == nil || coregate.ClassifyEvaluationError(context.Background(), err) != tc.reason {
					t.Fatalf("error=%v class=%q", err, coregate.ClassifyEvaluationError(context.Background(), err))
				}
				var pe *plugin.ProtocolError
				if !errors.As(err, &pe) {
					t.Fatalf("lost protocol error: %v", err)
				}
				if tc.unknown {
					var ee *coregate.EvaluationError
					var nf *plugin.GateNotFoundError
					if !errors.As(err, &ee) || ee.Reason != "provider_unavailable" || !errors.As(err, &nf) || nf.Gate != "check" || nf.Provider != "catalog" {
						t.Fatalf("unknown=%v", err)
					}
					if tc.name == "unknown-detail" && !reflect.DeepEqual(nf.Available, []string{"other"}) {
						t.Fatalf("available=%v", nf.Available)
					}
				}
			}
		})
	}
}

func TestCatalogGateRoutePrecedence(t *testing.T) {
	for _, claims := range []bool{false, true} {
		tr := &catalogTransport{response: &plugin.Response{Result: json.RawMessage(`{"passed":true,"gate_name":"check","violations":[]}`)}}
		review := &catalogTransport{response: tr.response}
		_, err := catalogAdapter(t, tr, review, claims).RunGates(context.Background(), []string{"check"}, coregate.StageOutput{Data: map[string]any{}})
		if err != nil {
			t.Fatal(err)
		}
		if (len(review.requests) == 1) != claims || (len(tr.requests) == 1) == claims {
			t.Fatalf("claims=%v catalog=%d review=%d", claims, len(tr.requests), len(review.requests))
		}
	}
}

func TestCatalogGateEvidenceTypes(t *testing.T) {
	input := coreworker.WorkflowGateInput{Root: "/workspace"}
	for _, data := range []any{input, &input, json.RawMessage(`{"root":"/workspace"}`), []byte(`{"root":"/workspace"}`), map[string]any{"root": "/workspace"}, map[string]string{"root": "/workspace"}} {
		tr := &catalogTransport{response: &plugin.Response{Result: json.RawMessage(`{"passed":true,"gate_name":"check","violations":[]}`)}}
		if _, err := catalogAdapter(t, tr, nil, false).RunGates(context.Background(), []string{"check"}, coregate.StageOutput{Data: data}); err != nil {
			t.Fatalf("%T: %v", data, err)
		}
	}
	for _, data := range []any{"/workspace", 42, struct{ Root string }{"/workspace"}, (*coreworker.WorkflowGateInput)(nil), json.RawMessage(`[]`)} {
		tr := &catalogTransport{}
		_, err := catalogAdapter(t, tr, nil, false).RunGates(context.Background(), []string{"check"}, coregate.StageOutput{Data: data})
		if err == nil || coregate.ClassifyEvaluationError(context.Background(), err) != "" || len(tr.requests) != 0 {
			t.Fatalf("%T: err=%v calls=%d", data, err, len(tr.requests))
		}
	}
}

func TestCatalogMalformedEvidenceKindSurvives(t *testing.T) {
	tr := &catalogTransport{err: &plugin.ProtocolError{Code: "INVALID_PARAMS", Message: "script_path required", Details: map[string]any{"error_kind": "malformed_evidence"}}}
	adapter := catalogAdapter(t, tr, nil, false)
	_, err := adapter.RunGates(context.Background(), []string{"check"}, coregate.StageOutput{Data: coreworker.WorkflowGateInput{Root: t.TempDir()}})
	if coregate.ClassifyEvaluationError(context.Background(), err) != "" {
		t.Fatalf("malformed evidence became eligible: %v", err)
	}
	var kind interface{ ErrorKind() string }
	if !errors.As(err, &kind) || kind.ErrorKind() != "malformed_evidence" {
		t.Fatalf("structured kind lost: %v", err)
	}
}
