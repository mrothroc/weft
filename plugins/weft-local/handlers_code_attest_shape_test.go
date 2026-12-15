package weftlocal

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TestCodeAttestHandlerIsUnregistered pins the prep-PR boundary: the handler
// decodes the documented request shape, but the action is not registered and
// is unreachable through any user request until the registration PR lands.
func TestCodeAttestHandlerIsUnregistered(t *testing.T) {
	p := &Plugin{handlers: map[string]HandlerFunc{}}
	p.registerCodeHandlers()
	if _, ok := p.handlers["code.attest"]; ok {
		t.Fatal("code.attest must not be registered in this prep PR")
	}
	// Pin the pending handler's exact signature; this is the non-tautological
	// reference that keeps it live until the registration PR.
	handler := (*Plugin).codeAttest
	expected := func(*Plugin, context.Context, codeAttestParams) (HandlerResult, error) { return HandlerResult{}, nil }
	if reflect.TypeOf(handler) != reflect.TypeOf(expected) {
		t.Fatalf("code attest handler signature = %v, want %v", reflect.TypeOf(handler), reflect.TypeOf(expected))
	}
	if reflect.TypeFor[codeAttestParams]().Kind() != reflect.Struct {
		t.Fatal("code attest params must decode from a struct")
	}
	raw := []byte(`{"action":"attest","project_id":"p","release_id":"r","input_id":"i","reviewer_id":"rev","reviewer_kind":"agent","disposition":"APPROVED","summary":"s"}`)
	var params codeAttestParams
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatal(err)
	}
	if params.ProjectID != "p" || params.ReviewerKind != "agent" || params.Disposition != "APPROVED" || params.Summary != "s" {
		t.Fatalf("decoded params = %+v", params)
	}
}

// TestCodeAttestParamsHaveNoTrustLabel documents that the `code attest`
// request shape has no trust-label field, so a caller cannot name one. The
// dispatch-level consumption guard (paramcontract.RefuseUnknown) is wired only
// through registerHandler, and this action is deliberately unregistered in
// this prep PR, so no generated contract exists for it. The handler's own
// json.Unmarshal decode therefore ignores an injected `trust_kind` key rather
// than refusing it; the unconsumed-parameter refusal arrives with the
// registration PR.
func TestCodeAttestParamsHaveNoTrustLabel(t *testing.T) {
	paramType := reflect.TypeFor[codeAttestParams]()
	for i := 0; i < paramType.NumField(); i++ {
		if strings.Contains(strings.ToLower(paramType.Field(i).Name), "trust") {
			t.Fatalf("codeAttestParams field %q names a trust label", paramType.Field(i).Name)
		}
	}
	raw := []byte(`{"action":"attest","project_id":"p","release_id":"r","input_id":"i","reviewer_id":"rev","reviewer_kind":"agent","disposition":"APPROVED","summary":"s","trust_kind":"deterministic"}`)
	var params codeAttestParams
	if err := json.Unmarshal(raw, &params); err != nil {
		t.Fatalf("handler decoder refused the payload: %v", err)
	}
	if params.ProjectID != "p" || params.ReviewerID != "rev" {
		t.Fatalf("decoded params = %+v", params)
	}
}
