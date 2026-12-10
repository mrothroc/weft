// Tests for the text-format wrapper that restores human-readable table
// output on `weft <tool> list` while keeping the JSON envelope reachable
// via `--output-format json` or the legacy boolean `--json`.
package pluginproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

// fakeListResponse builds a fakeTransport that returns a list envelope
// when send is invoked. items are converted to map[string]any so the
// caller can verify column extraction against a known shape.
func fakeListResponse(items []map[string]any, pagination map[string]any) *fakeTransport {
	envelope := map[string]any{
		"items":      items,
		"pagination": pagination,
	}
	raw, _ := json.Marshal(envelope)
	return &fakeTransport{
		resp: &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(raw)},
	}
}

func listSchema() map[string]any {
	return map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []any{"list"}},
			"limit":  map[string]any{"type": "integer"},
			"offset": map[string]any{"type": "integer"},
			"status": map[string]any{"type": "string"},
		},
	}
}

// TestTextFormat_ListRendersTableByDefault is the AC happy path: calling
// `weft <tool> list` without --json renders a tab-aligned table with
// columns auto-detected from the items array.
func TestTextFormat_ListRendersTableByDefault(t *testing.T) {
	items := []map[string]any{
		{"id": "T1", "title": "first task", "status": "active"},
		{"id": "T2", "title": "second task", "status": "done"},
	}
	transport := fakeListResponse(items, map[string]any{"limit": 50, "offset": 0, "count": 2, "has_more": false})
	bt := app.ActiveBundleTool{
		Name:        "tasks",
		Description: "Tasks fixture",
		Schema:      listSchema(),
		Component:   "tools",
		Timeout:     time.Second,
		OwnerPlugin: "fixture",
		Transport:   transport,
	}

	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	stdout, stderr, err := executeCommand(t, root, "tasks", "list")
	if err != nil {
		t.Fatalf("execute: %v\nstderr=%s", err, stderr)
	}

	// Default output should NOT be parseable as a list envelope.
	if strings.Contains(stdout, `"items"`) {
		t.Fatalf("expected text table, got JSON envelope:\n%s", stdout)
	}
	// Header row should list the auto-detected columns. Order is
	// alphabetic (deterministic, see pickColumns).
	if !strings.Contains(stdout, "id") || !strings.Contains(stdout, "status") || !strings.Contains(stdout, "title") {
		t.Fatalf("table missing expected headers:\n%s", stdout)
	}
	// Both rows should appear.
	if !strings.Contains(stdout, "T1") || !strings.Contains(stdout, "T2") {
		t.Fatalf("table missing expected rows:\n%s", stdout)
	}
	if !strings.Contains(stdout, "first task") || !strings.Contains(stdout, "second task") {
		t.Fatalf("table missing item values:\n%s", stdout)
	}
}

// TestTextFormat_JSONFlagReturnsRawEnvelope is the opposite AC: --json
// opts back into raw JSON output. The output must be parseable as the
// original envelope.
func TestTextFormat_JSONFlagReturnsRawEnvelope(t *testing.T) {
	items := []map[string]any{
		{"id": "R1", "name": "v1.0"},
	}
	transport := fakeListResponse(items, map[string]any{"limit": 50, "offset": 0, "count": 1, "has_more": false})
	bt := app.ActiveBundleTool{
		Name:        "releases",
		Description: "Releases fixture",
		Schema:      listSchema(),
		Component:   "tools",
		Timeout:     time.Second,
		OwnerPlugin: "fixture",
		Transport:   transport,
	}

	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	stdout, stderr, err := executeCommand(t, root, "releases", "list", "--json")
	if err != nil {
		t.Fatalf("execute: %v\nstderr=%s", err, stderr)
	}
	var envelope struct {
		Items      []map[string]any `json:"items"`
		Pagination map[string]any   `json:"pagination"`
	}
	if err := json.Unmarshal([]byte(stdout), &envelope); err != nil {
		t.Fatalf("--json output not parseable as envelope: %v\nstdout=%s", err, stdout)
	}
	if len(envelope.Items) != 1 || envelope.Items[0]["id"] != "R1" {
		t.Fatalf("envelope items unexpected: %#v", envelope.Items)
	}
}

// TestTextFormat_NonListActionsKeepJSONOutput verifies the wrapper only
// affects the list action. Other actions (e.g. get, status, create)
// keep their pre-existing JSON output so scripts that parse them
// continue to work.
func TestTextFormat_NonListActionsKeepJSONOutput(t *testing.T) {
	schema := map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action": map[string]any{"type": "string", "enum": []any{"get", "list"}},
			"id":     map[string]any{"type": "string"},
		},
	}
	transport := &fakeTransport{
		resp: &plugin.Response{Type: plugin.TypeResponse, Result: json.RawMessage(`{"id":"X","name":"value"}`)},
	}
	bt := app.ActiveBundleTool{
		Name:        "things",
		Description: "Things fixture",
		Schema:      schema,
		Component:   "tools",
		Timeout:     time.Second,
		OwnerPlugin: "fixture",
		Transport:   transport,
	}

	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	stdout, _, err := executeCommand(t, root, "things", "get", "--id", "X")
	if err != nil {
		t.Fatalf("execute get: %v", err)
	}
	if !strings.Contains(stdout, `"id":"X"`) {
		t.Fatalf("get action should emit raw JSON, got:\n%s", stdout)
	}
}

// TestTextFormat_EmptyListShowsNoItemsMarker prevents the regression of
// silent empty stdout when the items array is empty.
func TestTextFormat_EmptyListShowsNoItemsMarker(t *testing.T) {
	transport := fakeListResponse([]map[string]any{}, map[string]any{"limit": 50, "offset": 0, "count": 0, "has_more": false})
	bt := app.ActiveBundleTool{
		Name:        "designs",
		Description: "Designs fixture",
		Schema:      listSchema(),
		Component:   "tools",
		Timeout:     time.Second,
		OwnerPlugin: "fixture",
		Transport:   transport,
	}
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	stdout, _, err := executeCommand(t, root, "designs", "list")
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if !strings.Contains(stdout, "(no items)") {
		t.Fatalf("empty list should print marker, got %q", stdout)
	}
}

// TestTextFormat_NonEnvelopeResponsePassesThrough checks raw byte preservation.
func TestTextFormat_NonEnvelopeResponsePassesThrough(t *testing.T) {
	var stdout, stderr bytes.Buffer
	raw := []byte(`{"status":"ok","detail":"flat object"}` + "\n")
	if err := emitPluginStreams(raw, nil, app.ActiveBundleTool{}, outputTable, &stdout, &stderr); err != nil {
		t.Fatalf("emitPluginStreams: %v", err)
	}
	if stdout.String() != string(raw) {
		t.Fatalf("passthrough mutated raw: got %q want %q", stdout.String(), raw)
	}
}

// TestTextFormat_FormatCellHandlesEveryJSONShape pins the per-cell
// rendering rules so a future change to formatCell does not silently
// regress nil/bool/number/composite formatting.
func TestTextFormat_FormatCellHandlesEveryJSONShape(t *testing.T) {
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"nil", nil, "-"},
		{"string", "hello", "hello"},
		{"bool true", true, "true"},
		{"bool false", false, "false"},
		{"int via float64", float64(42), "42"},
		{"float", float64(3.14), "3.14"},
		{"map", map[string]any{"k": "v"}, `{"k":"v"}`},
		{"array", []any{"a", "b"}, `["a","b"]`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := formatCell(tc.in); got != tc.want {
				t.Errorf("formatCell(%#v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// TestTextFormat_DispatchErrorPropagatesUnmodified verifies that
// transport errors bypass text rendering and propagate to the caller
// with stderr OODA envelope intact. This is the "wrapper does not
// hide errors" invariant.
func TestTextFormat_DispatchErrorPropagatesUnmodified(t *testing.T) {
	transport := &fakeTransport{err: errOffline()}
	bt := app.ActiveBundleTool{
		Name:        "anything",
		Description: "fixture",
		Schema:      listSchema(),
		Component:   "tools",
		Timeout:     time.Second,
		OwnerPlugin: "fixture",
		Transport:   transport,
	}
	var stdout, stderr bytes.Buffer
	err := dispatchRendered(context.Background(), bt, map[string]any{"action": "list"}, &stdout, &stderr, outputTable)
	if err == nil {
		t.Fatal("expected error to propagate")
	}
	if stdout.Len() != 0 {
		t.Errorf("stdout should be empty on transport error, got %q", stdout.String())
	}
	if !strings.Contains(stderr.String(), "PROVIDER_UNAVAILABLE") {
		t.Errorf("stderr should contain OODA error code, got %q", stderr.String())
	}
}
