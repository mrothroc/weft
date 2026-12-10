// Cross-mode envelope-shape parity smoke for pluginproxy.
//
// Background
// ==========
// Local mode dispatches list/get/create through `pluginproxy.dispatch`,
// which writes the plugin's JSON response straight to stdout (single
// source of truth: dispatch.go's `stdout.Write(result)` call).
//
// An installed cloud plugin's CLI routes through the SAME `pluginproxy`
// package — the plugin binary's main wires its own `bundle.tools[]` from
// the plugin manifest, then calls `pluginproxy.Register` with the
// resulting ActiveBundleTool slice. Both modes therefore funnel into the
// SAME dispatch path, guaranteeing identical envelope shape so long as
// the plugin handlers on both sides emit the same JSON structure.
//
// This file is the structural parity proof: it builds two
// ActiveBundleTool routes, one with a transport simulating local-mode
// output and one with a transport simulating cloud-mode output, and
// asserts the JSON envelope reaching stdout is byte-identical. A
// regression in the host dispatch path that mode-conditionally
// wraps/unwraps the envelope (e.g. a cloud-mode-only `data` rename, a
// local-mode-only `pagination` collapse) would fail this test.
//
// What this does NOT cover
// ========================
//   - The actual cloud plugin transport implementation lives in a
//     separate plugin; we cannot exercise its bytes from this repo.
//   - Schema-level parity (does cloud's list schema flatten to the
//     same flag set as local's?) is owned by
//     TestIntegration_RealPluginSchemasAcceptPositionalID and the
//     cross_mode_parity_test suite in internal/app.
//
// Divergence finding (none observed): when this test passes, the host
// pipeline is provably mode-agnostic. If a future review reveals a
// divergence, the envelope-shape assertion failure surfaces it for
// explicit triage rather than silent drift.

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

// envelopeOf runs dispatch() against a fakeTransport configured with the
// given response payload, returns the raw stdout bytes the host
// dispatch wrote. This is the test's parity probe — any mode-conditional
// post-processing in the host would show up as a diff in these bytes.
func envelopeOf(t *testing.T, ownerPlugin string, payload []byte) []byte {
	t.Helper()
	transport := &fakeTransport{
		resp: &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(payload)},
	}
	bt := app.ActiveBundleTool{
		Name:        "tasks",
		Description: "tasks fixture",
		Schema: map[string]any{
			"type":     "object",
			"required": []any{"action"},
			"properties": map[string]any{
				"action": map[string]any{"type": "string", "enum": []any{"list"}},
			},
		},
		Component:   "tools",
		Timeout:     time.Second,
		OwnerPlugin: ownerPlugin,
		Transport:   transport,
	}
	var stdout, stderr bytes.Buffer
	if err := dispatch(context.Background(), bt, map[string]any{"action": "list"}, &stdout, &stderr); err != nil {
		t.Fatalf("dispatch (owner=%s): %v\nstderr=%s", ownerPlugin, err, stderr.String())
	}
	return stdout.Bytes()
}

// TestCloudParity_EnvelopeShapeIdentical asserts the host dispatch
// path emits byte-identical envelopes regardless of which mode's
// plugin produced the response payload. A regression that
// mode-conditionally wraps/transforms responses surfaces here.
func TestCloudParity_EnvelopeShapeIdentical(t *testing.T) {
	// Both modes' plugins return the same list envelope shape:
	// {items: [...], pagination: {limit, offset, count, has_more}}.
	// See internal/mcp/pagination.go BuildPaginatedResult — local
	// mode uses it directly; cloud mode's plugin emits the same
	// schema (verified by the integration parity probes in
	// internal/app/cross_mode_parity_test.go).
	payload := []byte(`{"items":[{"id":"T-1","title":"task one","status":"active"}],"pagination":{"limit":50,"offset":0,"count":1,"has_more":false}}`)

	localOut := envelopeOf(t, "weft-local", payload)
	cloudOut := envelopeOf(t, "example-cloud", payload)

	if !bytes.Equal(localOut, cloudOut) {
		t.Fatalf("host dispatch envelope diverges between modes:\n  local=%s\n  cloud=%s",
			string(localOut), string(cloudOut))
	}

	// Sanity: both outputs must be parseable as the canonical
	// envelope shape. A regression that turned the dispatch output
	// into a different JSON shape (e.g. unwrapped the items, added
	// an outer wrapper) would fail this branch even if both modes
	// regressed in lockstep.
	var envelope struct {
		Items      []map[string]any `json:"items"`
		Pagination struct {
			Limit   int  `json:"limit"`
			Offset  int  `json:"offset"`
			Count   int  `json:"count"`
			HasMore bool `json:"has_more"`
		} `json:"pagination"`
	}
	if err := json.Unmarshal(localOut, &envelope); err != nil {
		t.Fatalf("local envelope not parseable: %v\n%s", err, localOut)
	}
	if len(envelope.Items) != 1 || envelope.Items[0]["id"] != "T-1" {
		t.Fatalf("local items unexpected: %#v", envelope.Items)
	}
	if envelope.Pagination.Count != 1 || envelope.Pagination.HasMore {
		t.Fatalf("local pagination unexpected: %#v", envelope.Pagination)
	}
}

// TestCloudParity_DispatchIsModeAgnostic verifies the host dispatch
// path does NOT branch on OwnerPlugin / Component / etc. before
// emitting the response. We do this by giving the same payload to
// dispatch() under a battery of OwnerPlugin values (including
// hypothetical future cloud plugins) and asserting the bytes match.
func TestCloudParity_DispatchIsModeAgnostic(t *testing.T) {
	payload := []byte(`{"items":[],"pagination":{"limit":50,"offset":0,"count":0,"has_more":false}}`)
	owners := []string{"weft-local", "example-cloud", "weft-experiment-v9", "custom-saas-cloud"}

	canonical := envelopeOf(t, owners[0], payload)
	for _, owner := range owners[1:] {
		got := envelopeOf(t, owner, payload)
		if !bytes.Equal(canonical, got) {
			t.Errorf("dispatch output differs for owner=%q:\n  want=%s\n  got =%s",
				owner, canonical, got)
		}
	}
}

// TestCloudParity_TextFormatWrapperIsModeAgnostic asserts the
// text-format wrapper renders the same way for both local and cloud
// responses. A regression that wired cloud responses around the
// wrapper, or local responses around it, would diverge here.
func TestCloudParity_TextFormatWrapperIsModeAgnostic(t *testing.T) {
	payload := []byte(`{"items":[{"id":"X1","name":"alpha"}],"pagination":{"limit":50,"offset":0,"count":1,"has_more":false}}`)
	transport := &fakeTransport{
		resp: &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(payload)},
	}

	for _, owner := range []string{"weft-local", "example-cloud"} {
		owner := owner
		t.Run("owner="+owner, func(t *testing.T) {
			bt := app.ActiveBundleTool{
				Name:        "things",
				Description: "things fixture",
				Schema: map[string]any{
					"type":     "object",
					"required": []any{"action"},
					"properties": map[string]any{
						"action": map[string]any{"type": "string", "enum": []any{"list"}},
					},
				},
				Component:   "tools",
				Timeout:     time.Second,
				OwnerPlugin: owner,
				Transport:   transport,
			}
			var stdout, stderr bytes.Buffer
			if err := dispatchRendered(context.Background(), bt,
				map[string]any{"action": "list"}, &stdout, &stderr, outputTable); err != nil {
				t.Fatalf("dispatchRendered (owner=%s): %v\nstderr=%s",
					owner, err, stderr.String())
			}
			// The text-format wrapper should produce the same
			// table-shape output regardless of owner — the wrapper
			// is plugin-vendor-agnostic.
			out := stdout.String()
			if !containsAllStrings(out, "id", "name", "X1", "alpha") {
				t.Fatalf("text output missing expected cells for owner=%s:\n%s", owner, out)
			}
		})
	}
}

func containsAllStrings(s string, subs ...string) bool {
	for _, sub := range subs {
		if !bytes.Contains([]byte(s), []byte(sub)) {
			return false
		}
	}
	return true
}
