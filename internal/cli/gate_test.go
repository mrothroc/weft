package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

func TestGateResultContract(t *testing.T) {
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{"passed":false,"gate_name":"sample","violations":[]}`, true},
		{`{"passed":true,"gate_name":"sample","violations":[]}`, true},
		{`{"passed":true,"violations":[]}`, false},
		{`null`, false},
		{`{}`, false},
		{`{"passed":null}`, false},
		{`{"passed":true,"gate_name":"other","violations":[]}`, false},
		{`{"passed":true,"gate_name":"sample"}`, false},
		{`{"passed":true,"gate_name":"sample","violations":null}`, false},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			_, err := plugin.DecodeGateResult("sample", "gates", json.RawMessage(tc.raw))
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
		})
	}
	raw := json.RawMessage(`{"passed":false,"gate_name":"sample","details":{"opaque":[1,2]}}`)
	r, err := plugin.DecodeGateResult("sample", "review", raw)
	if err != nil {
		t.Fatal(err)
	}
	e := gateResultEnvelope(newGateEnvelope("sample", "review"), r, raw)
	if err != nil || e.Code != "GATE_FAILED" || len(e.Result) == 0 {
		t.Fatalf("review result: %+v %v", e, err)
	}
}

func TestGateResultSkippedGuidance(t *testing.T) {
	raw := json.RawMessage(`{"passed":true,"gate_name":"sample","evaluation_skipped":true,"reason":"Nothing checked.","violations":[]}`)
	r, err := plugin.DecodeGateResult("sample", "gates", raw)
	if err != nil {
		t.Fatal(err)
	}
	e := gateResultEnvelope(newGateEnvelope("sample", "gates"), r, raw)
	if e.Code != "GATE_PASSED" || !*e.Passed || string(e.Result) != string(raw) ||
		!strings.Contains(e.Guidance, "supplies no evaluated pass evidence") || !strings.Contains(e.Guidance, r.Reason) {
		t.Fatalf("skipped verdict should permit advancement and disclose its reason: %+v", e)
	}
}

func TestGateProtocolClassification(t *testing.T) {
	for _, tc := range []struct {
		code    string
		details map[string]any
		exit    int
	}{
		{"UNKNOWN_GATE", nil, 3},
		{"INVALID_PARAMS", map[string]any{"error_kind": "malformed_evidence"}, 4},
		{"NOT_FOUND", nil, 7},
		{"INVALID_RESULT", nil, 7},
		{"METHOD_NOT_FOUND", nil, 6},
		{"NOT_FOUND", map[string]any{"error_kind": "method_not_found"}, 6},
	} {
		err := classifyGateProtocolError(newGateEnvelope("sample", "review"), &plugin.ProtocolError{Code: tc.code, Details: tc.details})
		var ge *gateCommandError
		if !errors.As(err, &ge) || ge.exit != tc.exit {
			t.Fatalf("%s: got %v, want exit %d", tc.code, err, tc.exit)
		}
	}
}

func TestGateStartupSelection(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"gate"}, false},
		{[]string{"gate", "run", "sample"}, false},
		{[]string{"--db", "gate", "tasks", "list"}, true},
		{[]string{"projects", "list"}, true},
		{[]string{"version"}, false},
	} {
		if got := shouldRegisterStartupPluginCommands(resolveInvocation(rootCmd, tc.args)); got != tc.want {
			t.Errorf("%v: got %v", tc.args, got)
		}
	}
}

func TestGateRunHelpShowsReviewKind(t *testing.T) {
	help := gateRunCmd.UsageString()
	_, example, found := strings.Cut(help, "weft gate run code_review --surface review --evidence '")
	evidence, _, closed := strings.Cut(example, "'")
	if !found || !closed {
		t.Fatalf("gate run help lacks a review evidence example:\n%s", help)
	}
	params, err := plugin.GateRequestParams("code_review", "review", json.RawMessage(evidence))
	if err != nil || !strings.Contains(string(params), `"review_kind":"change"`) {
		t.Fatalf("help example produced %s, error %v", params, err)
	}
}

func TestGateReviewParams(t *testing.T) {
	body, err := plugin.GateRequestParams("sample", "review", []byte(`{"project_data":{"x":true},"review_kind":"sample-kind"}`))
	if err != nil || string(body) != `{"gate_name":"sample","type":"sample","review_kind":"sample-kind","project_data":{"x":true}}` {
		t.Fatalf("unexpected canonical request: %s, error: %v", body, err)
	}
	for _, raw := range []string{
		`{"gate_name":"other","project_data":{}}`,
		`{"gate_name":null,"project_data":{}}`,
		`{"project_data":null,"type":null}`,
		`{"input":{}}`,
		`{"project_data":{},"extra":true}`,
	} {
		if _, err := plugin.GateRequestParams("sample", "review", []byte(raw)); err == nil {
			t.Fatalf("invalid review evidence was accepted: %s", raw)
		}
	}
}

func TestGateFailureWireContract(t *testing.T) {
	for exit, code := range gateExitCodes {
		t.Run(code, func(t *testing.T) {
			details := map[string]any{"reason": "startup_failure"}
			err := gateFailure(newGateEnvelope("sample", "auto"), exit, "original message", details)
			var ge *gateCommandError
			if !errors.As(err, &ge) {
				t.Fatal(err)
			}
			raw, err := json.Marshal(ge.envelope)
			if err != nil {
				t.Fatal(err)
			}
			var envelope map[string]any
			if err := json.Unmarshal(raw, &envelope); err != nil {
				t.Fatal(err)
			}
			body := envelope["error"].(map[string]any)
			gotDetails := body["details"].(map[string]any)
			if len(body) != 3 || body["code"] != code || body["message"] != "original message" ||
				gotDetails["reason"] != "startup_failure" || gotDetails["next_action"] != gateNextActions[exit] {
				t.Fatalf("unexpected canonical error body: %s", raw)
			}
			if len(details) != 1 {
				t.Fatalf("mutated caller details: %v", details)
			}
		})
	}
}

func TestGateUnavailableCLIContract(t *testing.T) {
	for _, row := range []struct {
		code string
		exit int
	}{
		{"INTERNAL_ERROR", 5}, {"HTTP_503", 5}, {"TIMEOUT", 5}, {"PLUGIN_CRASHED", 5}, {"HTTP_429", 5}, {"HTTP_408", 5},
		{"UNAUTHORIZED", 7}, {"FORBIDDEN", 7}, {"INVALID_PARAMS", 7}, {"CONFLICT", 7}, {"UNKNOWN_GATE", 3}, {"METHOD_NOT_FOUND", 6},
	} {
		err := classifyGateProtocolError(newGateEnvelope("check", "review"), &plugin.ProtocolError{Code: row.code, Message: "diagnostic"})
		var ge *gateCommandError
		if !errors.As(err, &ge) || ge.exit != row.exit {
			t.Errorf("%s error=%v want exit %d", row.code, err, row.exit)
		}
	}
}

// A protocol error carried in resp.Error now uses the same unavailable
// classification as a thrown transport error. These inputs previously exited 7.
func TestGateResponseCrashTimeoutReclassification(t *testing.T) {
	for _, row := range []struct{ code, reason string }{
		{"PLUGIN_CRASHED", "plugin_disconnected"}, {"TIMEOUT", "evaluation_deadline"},
		{"INTERNAL_ERROR", "provider_error"}, {"HTTP_503", "provider_error"}, {"HTTP_429", "provider_busy"},
	} {
		resp := &plugin.Response{Error: &plugin.ProtocolError{Code: row.code, Message: "provider diagnostic"}}
		err := classifyGateProtocolError(newGateEnvelope("check", "review"), resp.Error)
		var ge *gateCommandError
		if !errors.As(err, &ge) || ge.exit != 5 || ge.envelope.Code != "PLUGIN_UNAVAILABLE" || ge.envelope.Error.Details["reason"] != row.reason {
			t.Fatalf("%s: %#v", row.code, err)
		}
	}
}

func TestGateStartupReason(t *testing.T) {
	typed := func(causes ...error) error {
		e := &app.PluginStartupError{}
		for _, cause := range causes {
			e.Failures = append(e.Failures, app.PluginStartupFailure{Plugin: "fixture", Err: cause})
		}
		return fmt.Errorf("initializing application: %w", e)
	}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"handshake", typed(plugin.ErrHandshakeTimeout), "handshake_deadline"},
		{"startup", typed(plugin.ErrStartupTimeout), "handshake_deadline"},
		{"eof", typed(plugin.ErrPluginEOF), "activation_failure"},
		{"version", typed(plugin.ErrVersionMismatch), "activation_failure"},
		{"transport", typed(errors.New("transport start")), "activation_failure"},
		{"mixed", typed(plugin.ErrPluginEOF, plugin.ErrHandshakeTimeout), "handshake_deadline"},
		{"mixed-reversed", typed(plugin.ErrStartupTimeout, plugin.ErrPluginEOF), "handshake_deadline"},
		{"unrelated-joined-timeout", errors.Join(typed(plugin.ErrPluginEOF), plugin.ErrHandshakeTimeout), "activation_failure"},
		{"missing-project", errors.New("no weft project found"), "startup_failure"},
		{"config", errors.New("invalid config"), "startup_failure"},
		{"no-provider", errors.New("no storage backend available: no active plugin provides the storage component (install and enable a storage-providing plugin)"), "startup_failure"},
		{"deadline", context.DeadlineExceeded, "startup_failure"},
		{"bare-sentinel", plugin.ErrHandshakeTimeout, "startup_failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := gateStartupReason(tc.err); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}
