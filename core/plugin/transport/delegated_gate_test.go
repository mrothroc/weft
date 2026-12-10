package transport

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestGateExecutionCredentialCodec(t *testing.T) {
	const token = "fixture-gate-wire-secret"
	base := Request{Type: TypeRequest, Component: "fixture", Method: "evaluate", Params: json.RawMessage(`{"proof":true}`), RequestID: "request"}
	var output bytes.Buffer
	if err := WriteGateRequest(NewWriter(&output), base, NewGateExecutionCredential("task", token)); err != nil {
		t.Fatal(err)
	}
	req, got, err := DecodeGateRequest(output.Bytes(), true)
	if err != nil || got == nil || got.Token() != token || got.TaskID() != "task" || string(req.Params) != string(base.Params) {
		t.Fatal("delegated frame did not round trip")
	}
	ordinary, _ := json.Marshal(req)
	if bytes.Contains(ordinary, []byte(token)) || bytes.Contains(ordinary, []byte("execution_credential")) {
		t.Fatal("ordinary request contains credential")
	}
	if _, _, err := DecodeGateRequest(output.Bytes(), false); err == nil {
		t.Fatal("unnegotiated credential admitted")
	}
	for _, member := range []string{
		`"execution_credential":null`,
		`"Execution_Credential":{}`,
		`"execution_credential":{"task_id":"task","Token":"` + token + `"}`,
		`"execution_credential":{"task_id":"task","token":"` + token + `","token":"` + token + `"}`,
		`"execution_credential":{"task_id":"task","token":"` + token + `","extra":null}`,
		`"execution_credential":{"task_id":"task","token":null}`,
		`"execution_credential":{"task_id":"task"}`,
	} {
		_, _, err := DecodeGateRequest([]byte(strings.TrimSuffix(string(ordinary), "}")+","+member+"}"), true)
		if err == nil || strings.Contains(err.Error(), token) {
			t.Fatal("malformed credential was accepted or exposed")
		}
	}
}

func TestGateExecutionCredentialOmittedFromBaseFrame(t *testing.T) {
	base := Request{Type: TypeRequest, Component: "fixture", Method: "evaluate", Params: json.RawMessage(`{}`), RequestID: "request"}
	var output bytes.Buffer
	if err := WriteGateRequest(NewWriter(&output), base, nil); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(output.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["execution_credential"]; present {
		t.Fatal("ordinary frame included the extension field")
	}
	req, credential, err := DecodeGateRequest(output.Bytes(), false)
	if err != nil || credential != nil || req.RequestID != base.RequestID {
		t.Fatalf("ordinary frame did not decode without negotiation: %v", err)
	}
}
