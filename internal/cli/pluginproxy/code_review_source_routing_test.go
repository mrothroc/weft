package pluginproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

// The CLI `code review` command (and the equivalent `mcp code` tool) is
// proxy-generated and dispatches over stdio to whichever plugin owns the
// `code` tool. The host is a verbatim passthrough: dispatch writes the owning
// plugin's JSON result to stdout unchanged, and never synthesizes provenance
// of its own (keeping the host domain-neutral).
//
// These tests lock the observable provenance contract both review providers
// must honor through that passthrough:
//   - a cloud-capable provider returns a non-local `source` discriminator
//     (e.g. "cloud:code_review"), so callers and tests can tell a cloud
//     review apart from a deterministic local one;
//   - the local provider returns source "local".
//
// They use a stub transport rather than the real installed cloud plugin so
// they run hermetically (no network or auth). The live cloud path is covered
// by manual verification against the deployed review service.

// codeTool returns an ActiveBundleTool shaped like the `code` review tool: a
// "tools" component command with a review/status action enum, wired to the
// supplied transport.
func codeTool(transport plugin.Transport) app.ActiveBundleTool {
	return app.ActiveBundleTool{
		Name:        "code",
		Description: "AI-powered code review",
		Schema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"action": map[string]any{"type": "string", "enum": []any{"review", "status"}},
			},
		},
		Component:   "tools",
		Timeout:     time.Second,
		OwnerPlugin: "owner",
		Transport:   transport,
	}
}

// dispatchCodeReviewSource runs a `code review` dispatch against a transport
// that returns the supplied raw JSON result and returns the decoded
// top-level `source` field surfaced on stdout. ok reports whether a `source`
// key was present at all.
func dispatchCodeReviewSource(t *testing.T, rawResult string) (source string, ok bool) {
	t.Helper()
	transport := &fakeTransport{
		resp: &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(rawResult)},
	}
	var stdout, stderr bytes.Buffer
	if err := dispatch(context.Background(), codeTool(transport), map[string]any{"action": "review"}, &stdout, &stderr); err != nil {
		t.Fatalf("dispatch: %v\nstderr=%s", err, stderr.String())
	}
	var out struct {
		Source *string `json:"source"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("unmarshal stdout: %v\n%s", err, stdout.String())
	}
	if out.Source == nil {
		return "", false
	}
	return *out.Source, true
}

// TestCodeReview_CloudSourceSurfacedVerbatim asserts that when the owning
// plugin (the cloud provider) returns a cloud-shaped review result, the host
// surfaces a non-local `source` discriminator unchanged. This is the
// machine-checkable signal that `weft code review` routed to the cloud review
// service rather than the deterministic local gate.
func TestCodeReview_CloudSourceSurfacedVerbatim(t *testing.T) {
	cloudResult := `{"source":"cloud:code_review","outcome":"APPROVED","session_id":"abc-123","findings":[]}`
	source, ok := dispatchCodeReviewSource(t, cloudResult)
	if !ok {
		t.Fatal("cloud review result dropped the `source` discriminator at the host boundary")
	}
	if source == "local" {
		t.Fatalf("source = %q, want a non-local cloud discriminator", source)
	}
	if source != "cloud:code_review" {
		t.Fatalf("source = %q, want it surfaced verbatim as %q", source, "cloud:code_review")
	}
}

// TestCodeReview_LocalSourcePreserved asserts the Mode 1 fallback contract:
// when the owning plugin is the local provider, the host surfaces source
// "local" unchanged. With the cloud plugin absent, this is the deterministic
// path operators fall back to.
func TestCodeReview_LocalSourcePreserved(t *testing.T) {
	localResult := `{"source":"local","status":"approved","provider":"weft-local","mode":"local","findings":[]}`
	source, ok := dispatchCodeReviewSource(t, localResult)
	if !ok {
		t.Fatal("local review result dropped the `source` discriminator at the host boundary")
	}
	if source != "local" {
		t.Fatalf("source = %q, want %q", source, "local")
	}
}

func TestCodeReview_LocalStructuralScopePreserved(t *testing.T) {
	payload := json.RawMessage(`{"status":"approved","disposition":"APPROVED","review_scope":"structural","checks_run":["file-integrity"],"content_evaluated":false}`)
	transport := &fakeTransport{resp: &plugin.Response{Type: plugin.TypeResponse, Result: payload}}
	tool := codeTool(transport)
	tool.ServingIdentity = plugin.ServingPluginIdentity{ID: "weft-local", Origin: "bundled", Version: "0.1.0"}
	var stdout, stderr bytes.Buffer
	if err := dispatch(t.Context(), tool, map[string]any{"action": "review"}, &stdout, &stderr); err != nil {
		t.Fatalf("dispatch: %v\nstderr=%s", err, stderr.String())
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(stdout.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if string(result["review_scope"]) != `"structural"` || string(result["checks_run"]) != `["file-integrity"]` ||
		string(result["content_evaluated"]) != "false" || string(result["disposition"]) != `"APPROVED"` {
		t.Errorf("CLI lost the structural result: %s", stdout.Bytes())
	}
	if _, hasScore := result["score"]; hasScore || !bytes.Contains(result["_meta"], []byte(`"id":"weft-local"`)) {
		t.Errorf("CLI changed the response contract: %s", stdout.Bytes())
	}
}
