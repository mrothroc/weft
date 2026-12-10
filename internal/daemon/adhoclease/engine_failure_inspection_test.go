package adhoclease

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

func inspectStoredFail(t *testing.T, payload string) (uint64, *executor.FailureDiagnostic, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "daemon.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "CREATE TABLE adhoc_operations (operation_id TEXT, run_id TEXT, attempt INTEGER, kind TEXT, state TEXT, payload BLOB)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "INSERT INTO adhoc_operations VALUES ('one','fixture',1,'fail','confirmed',?)", []byte(payload)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	return InspectEngineFailure(t.Context(), path, "fixture")
}

const inspectedEngineReason = "ENGINE_RATE_LIMITED: stderr_tail (truncated): retained stderr"

// The fixtures come from the two writers: the local Reporter journals a
// failReport, the issuer journals the effect operation it signed.
func TestInspectEngineFailureDecodesBothStoredFailShapes(t *testing.T) {
	command, err := json.Marshal(daemonproto.TaskAdhocCommand{Message: inspectedEngineReason})
	if err != nil {
		t.Fatal(err)
	}
	effect := daemonproto.AdhocEffectOperation{Version: 2, Command: command}
	effect.OperationID, effect.Kind = "one", "fail"
	want := executor.FailureDiagnostic{Reason: executor.EngineRateLimited, Message: "retained stderr", MessageTruncated: true}
	for name, value := range map[string]any{"local report": failReport{Reason: inspectedEngineReason}, "issued effect": effect} {
		t.Run(name, func(t *testing.T) {
			op, err := NewOperation("fail", value)
			if err != nil {
				t.Fatal(err)
			}
			attempt, diagnostic, err := inspectStoredFail(t, string(op.Payload))
			if err != nil || attempt != 1 || diagnostic == nil || *diagnostic != want {
				t.Fatalf("attempt=%d diagnostic=%+v err=%v", attempt, diagnostic, err)
			}
		})
	}
}

// A stored fail operation whose shape has drifted from the declared payload
// must be refused, not reported as a confirmed terminal with no diagnostic.
func TestInspectEngineFailureRefusesUndeclaredFailPayload(t *testing.T) {
	for name, payload := range map[string]string{
		"renamed reason":          `{"version":1,"kind":"fail","value":{"failure_reason":"` + inspectedEngineReason + `"}}`,
		"extra local field":       `{"version":1,"kind":"fail","value":{"reason":"` + inspectedEngineReason + `","detail":"x"}}`,
		"extra envelope field":    `{"version":1,"kind":"fail","value":{"reason":"` + inspectedEngineReason + `"},"extra":1}`,
		"extra issued field":      `{"version":1,"kind":"fail","value":{"command":{"message":"` + inspectedEngineReason + `"},"undeclared":1}}`,
		"extra command field":     `{"version":1,"kind":"fail","value":{"command":{"message":"` + inspectedEngineReason + `","undeclared":1}}}`,
		"wrong-typed reason":      `{"version":1,"kind":"fail","value":{"reason":7}}`,
		"wrong-typed command":     `{"version":1,"kind":"fail","value":{"command":"` + inspectedEngineReason + `"}}`,
		"wrong-typed message":     `{"version":1,"kind":"fail","value":{"command":{"message":["` + inspectedEngineReason + `"]}}}`,
		"value is not an object":  `{"version":1,"kind":"fail","value":"` + inspectedEngineReason + `"}`,
		"reason and command both": `{"version":1,"kind":"fail","value":{"reason":"` + inspectedEngineReason + `","command":{"message":"x"}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			attempt, diagnostic, err := inspectStoredFail(t, payload)
			if err == nil {
				t.Fatalf("accepted undeclared payload: attempt=%d diagnostic=%+v", attempt, diagnostic)
			}
			if attempt != 0 || diagnostic != nil {
				t.Fatalf("refusal leaked a result: attempt=%d diagnostic=%+v err=%v", attempt, diagnostic, err)
			}
		})
	}
}
