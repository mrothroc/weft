package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"wefthq.dev/weft/core/gate"
)

type directGateTransport struct{ err error }

func TestDecodeGateResultEvaluationSkipped(t *testing.T) {
	for _, tc := range []struct {
		name, members string
		wantError     bool
	}{
		{"legacy", `"passed":true`, false},
		{"skipped", `"passed":true,"evaluation_skipped":true`, false},
		{"null", `"passed":true,"evaluation_skipped":null`, true},
		{"string", `"passed":true,"evaluation_skipped":"true"`, true},
		{"rejected_skip", `"passed":false,"evaluation_skipped":true`, true},
		{"inapplicable_skip", `"passed":false,"not_applicable":true,"evaluation_skipped":true,"reason":"fixture"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result, err := DecodeGateResult("check", "gates", json.RawMessage(`{"gate_name":"check","violations":[],`+tc.members+`}`))
			if (err != nil) != tc.wantError {
				t.Fatalf("decode error=%v, want error=%t", err, tc.wantError)
			}
			if tc.name != "skipped" || err != nil {
				return
			}
			payload, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			var decoded map[string]any
			if err := json.Unmarshal(payload, &decoded); err != nil || decoded["evaluation_skipped"] != true {
				t.Fatalf("skip marker missing on decoded result: %s (%v)", payload, err)
			}
		})
	}
}

func (t *directGateTransport) Send(context.Context, *Request) (*Response, error) { return nil, t.err }
func (t *directGateTransport) Listen(context.Context) <-chan Message {
	ch := make(chan Message)
	close(ch)
	return ch
}
func (t *directGateTransport) Close() error { return nil }

func TestEvaluateGatesComponentUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		reason string
	}{
		{"absent", nil, "provider_unavailable"},
		{"crash", &ProtocolError{Code: "PLUGIN_CRASHED"}, "plugin_disconnected"},
		{"eof", ErrPluginEOF, "plugin_disconnected"},
		{"transport", fmt.Errorf("transport send failed"), "transport_failure"},
		{"deadline", context.DeadlineExceeded, "evaluation_deadline"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pm := NewPluginManager()
			if tc.err != nil {
				pm.InsertTestPlugin("catalog", &ManagedPlugin{Discovered: DiscoveredPlugin{Manifest: &Manifest{Name: "catalog"}}, State: StateActive, ActiveComps: map[string]bool{"gates": true}, Transport: &directGateTransport{err: tc.err}})
			}
			_, err := EvaluateGatesComponent(context.Background(), NewComponentRouter(pm), "check", json.RawMessage(`{}`))
			var ee *gate.EvaluationError
			if !errors.As(err, &ee) || ee.Reason != tc.reason || gate.ClassifyEvaluationError(context.Background(), err) != tc.reason {
				t.Fatalf("error=%v want typed %s", err, tc.reason)
			}
		})
	}
}

func TestOwnerDeclaresGateActiveOwner(t *testing.T) {
	for _, tc := range []struct {
		name, manifest string
		state          PluginState
		want           bool
	}{
		{"catalog", `{"bundle":{"gates":[{"name":"check"}]}}`, StateActive, true},
		{"inactive", `{"bundle":{"gates":[{"name":"check"}]}}`, StateLoaded, false},
		{"exact-name", `{"bundle":{"gates":[{"name":"check-other"}]}}`, StateActive, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m Manifest
			if err := json.Unmarshal([]byte(tc.manifest), &m); err != nil {
				t.Fatal(err)
			}
			m.Name = "catalog"
			pm := NewPluginManager()
			pm.InsertTestPlugin("catalog", &ManagedPlugin{Discovered: DiscoveredPlugin{Manifest: &m}, State: tc.state, ActiveComps: map[string]bool{"gates": true}})
			if got := NewComponentRouter(pm).OwnerDeclaresGate("gates", "check"); got != tc.want {
				t.Fatalf("got %v want %v", got, tc.want)
			}
		})
	}
	for _, declaration := range []string{`"handles_gate_types":["check"]`, `"config":{"types":["check"]}`} {
		var m Manifest
		if err := json.Unmarshal([]byte(`{"name":"judge","components":{"review":{"enabled":true,`+declaration+`}}}`), &m); err != nil {
			t.Fatal(err)
		}
		pm := NewPluginManager()
		pm.InsertTestPlugin("judge", &ManagedPlugin{Discovered: DiscoveredPlugin{Manifest: &m}, State: StateActive, ActiveComps: map[string]bool{"review": true}})
		if !NewComponentRouter(pm).OwnerDeclaresGate("review", "check") {
			t.Fatalf("declaration not read: %s", declaration)
		}
	}
}

func TestDecodeNoChangeRequiresEvaluatedPass(t *testing.T) {
	for _, tc := range []struct {
		members string
		valid   bool
	}{
		{`"passed":true`, true},
		{`"passed":false`, false},
		{`"passed":true,"evaluation_skipped":true`, false},
	} {
		_, err := DecodeGateResult("check", "gates", json.RawMessage(`{"gate_name":"check","violations":[],"no_change_validated":true,`+tc.members+`}`))
		if (err == nil) != tc.valid {
			t.Fatalf("%s: got %v, want valid=%t", tc.members, err, tc.valid)
		}
	}
}

func TestDecodeRejectionDiagnostic(t *testing.T) {
	for _, tc := range []struct {
		fields string
		valid  bool
	}{
		{`"passed":false`, true},
		{`"passed":false,"diagnostic":"detail"`, true},
		{`"passed":true,"diagnostic":"detail"`, false},
		{`"passed":false,"not_applicable":true,"reason":"absent","diagnostic":"detail"`, false},
		{`"passed":false,"diagnostic":null`, false},
		{`"passed":false,"diagnostic":42`, false},
		{`"passed":false,"diagnostic":"  "`, false},
		{`"passed":false,"diagnostic":"a\nb"`, false},
		{`"passed":false,"diagnostic":"a","Diagnostic":"b"`, false},
		{`"passed":false,"diagnostic":"a","diagnostic":"b"`, false},
		{fmt.Sprintf(`"passed":false,"diagnostic":"%0512d"`, 1), true},
		{fmt.Sprintf(`"passed":false,"diagnostic":"%0513d"`, 1), false},
	} {
		_, err := DecodeGateResult("fixture", "gates", []byte(`{"gate_name":"fixture","violations":[],`+tc.fields+`}`))
		if (err == nil) != tc.valid {
			t.Errorf("%s: %v", tc.fields, err)
		}
	}
}
