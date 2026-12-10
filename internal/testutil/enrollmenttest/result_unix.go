//go:build unix

package enrollmenttest

import (
	"encoding/json"
	"testing"
)

func ResultFromOutput(t *testing.T, root string, out, diag []byte, e error) Result {
	t.Helper()
	if e != nil {
		t.Fatalf("enroll failed: %v: %s", e, diag)
	}
	if len(diag) != 0 {
		t.Fatalf("success diagnostic: %s", diag)
	}
	var got Result
	if e = json.Unmarshal(out, &got); e != nil {
		t.Fatalf("invalid success object: %s", out)
	}
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(out, &fields)
	if len(fields) != 4 || got.Version != 1 || got.SourceRoot != root || got.IssuerID == "" || got.IssuerEpoch == "" {
		t.Fatalf("invalid closed enrollment contract: %s", out)
	}
	return got
}

type Result struct {
	Version     int    `json:"version"`
	SourceRoot  string `json:"source_root"`
	IssuerID    string `json:"issuer_id"`
	IssuerEpoch string `json:"issuer_epoch"`
}

func RequireKind(t *testing.T, out, diag []byte, err error, kind string) {
	t.Helper()
	if err == nil || len(out) != 0 {
		t.Fatalf("expected %s refusal, got %s %s (%v)", kind, out, diag, err)
	}
	var envelope struct {
		Error struct {
			Code    string `json:"code"`
			Details struct {
				Kind string `json:"error_kind"`
			} `json:"details"`
		} `json:"error"`
	}
	if e := json.Unmarshal(diag, &envelope); e != nil || envelope.Error.Details.Kind != kind {
		t.Fatalf("expected safe kind %s, got %s", kind, diag)
	}
	expectedCode := "CONFLICT"
	switch kind {
	case "adhoc_enrollment_invalid_argument":
		expectedCode = "INVALID_PARAMS"
	case "adhoc_enrollment_missing":
		expectedCode = "NOT_FOUND"
	case "adhoc_enrollment_unavailable":
		expectedCode = "INTERNAL"
	}
	if envelope.Error.Code != expectedCode {
		t.Fatalf("expected safe code %s for %s, got %s", expectedCode, kind, envelope.Error.Code)
	}
}
