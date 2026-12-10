package routing

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"testing"

	coreresult "wefthq.dev/weft/core/result"
)

func TestIntegration_ResultEnvelopeDispatchRoundTrip(t *testing.T) {
	details := json.RawMessage(`{"audit":{"runner":"routing-test","attempt":1},"labels":["neutral","opaque"]}`)
	want := coreresult.Result{
		Passed:   false,
		GateName: "contract-route",
		Reason:   "dispatcher returned neutral envelope",
		Violations: []coreresult.Violation{
			{
				Type:        "correctness",
				Description: "returned fixture violation",
				Severity:    "HIGH",
			},
			{
				Type:        "coverage",
				Description: "details payload must stay opaque",
				Severity:    "INFO",
			},
		},
		Details: details,
	}

	r := NewRouteRegistry()
	if err := r.Register(Route{
		Name:  "result-envelope",
		Verbs: []Verb{VerbAction},
		Dispatcher: func(_ context.Context, _ Invocation) (json.RawMessage, error) {
			return json.Marshal(want)
		},
	}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	params := wireParams(t, "result-envelope", map[string]any{"action": "emit"})
	body, err := r.Dispatch(context.Background(), params)
	if err != nil {
		t.Fatalf("Dispatch: %v", err)
	}

	var got coreresult.Result
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatalf("unmarshal result envelope: %v", err)
	}

	if got.Passed != want.Passed {
		t.Errorf("Passed = %v, want %v", got.Passed, want.Passed)
	}
	if got.GateName != want.GateName {
		t.Errorf("GateName = %q, want %q", got.GateName, want.GateName)
	}
	if got.Reason != want.Reason {
		t.Errorf("Reason = %q, want %q", got.Reason, want.Reason)
	}
	if !reflect.DeepEqual(got.Violations, want.Violations) {
		t.Errorf("Violations mismatch:\n got:  %#v\n want: %#v", got.Violations, want.Violations)
	}
	if !bytes.Equal(got.Details, want.Details) {
		t.Errorf("Details bytes = %s, want %s", got.Details, want.Details)
	}
}
