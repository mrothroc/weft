// The CLI half of "a release-scoped code review is reachable from the CLI".
//
// The deploy contract makes the CLI the only supported surface for
// in_progress -> deployed (the gate reads the calling process's cwd), and the
// release_shipped gate refuses without a RELEASE-SCOPED code-review row. Those
// two rules are only jointly satisfiable if `release_id` can be sent from the
// CLI. This test pins the host's half of that: the generated `code review`
// subcommand must register the flag AND route its value to the plugin under
// the wire key `release_id`.
//
// The fixture schema is shaped like the INSTALLED cloud plugin's
// code.schema.json rather than the bundled weft-local one: every property is
// declared at the TOP level and each oneOf branch carries only its `action`
// const. That shape is deliberate — it is the shape the host must handle to
// make this reachable in production, and the bundled plugin (which declares no
// release_id at all) cannot exercise it.
package pluginproxy

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
)

// cloudShapedCodeSchema mirrors the installed cloud plugin's code tool: top
// level properties, action-only oneOf branches.
func cloudShapedCodeSchema() map[string]any {
	str := func(desc string) map[string]any {
		return map[string]any{"type": "string", "description": desc}
	}
	return map[string]any{
		"type":     "object",
		"required": []any{"action"},
		"properties": map[string]any{
			"action":      map[string]any{"type": "string", "enum": []any{"review", "status"}},
			"code_files":  str("files to review"),
			"guidance":    str("what was implemented"),
			"root":        str("absolute root"),
			"release_id":  str("Release ID for release-specific acceptance criteria"),
			"review_kind": map[string]any{"type": "string", "enum": []any{"change", "release"}},
			"project_id":  str("Project ID"),
			"format":      str("output format"),
			"session_id":  str("session id"),
			"auto_create_tasks": map[string]any{
				"type": "boolean", "description": "create tasks from findings",
			},
			"force": map[string]any{"type": "boolean", "description": "force"},
		},
		"oneOf": []any{
			map[string]any{"properties": map[string]any{"action": map[string]any{"const": "review"}}},
			map[string]any{"properties": map[string]any{"action": map[string]any{"const": "status"}}},
		},
	}
}

func registerCloudShapedCode(t *testing.T, transport plugin.Transport) *cobra.Command {
	t.Helper()
	raw := cloudShapedCodeSchema()
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := Register(root, []app.ActiveBundleTool{{
		Name:          "code",
		Description:   "Cloud-shaped code fixture",
		Schema:        mcp.FlattenPluginSchema(raw),
		ActionSchemas: mcp.ActionSchemasByName(raw),
		Component:     "tools",
		Timeout:       time.Second,
		OwnerPlugin:   "cloud-fixture",
		Transport:     transport,
	}}); err != nil {
		t.Fatalf("Register: %v", err)
	}
	return root
}

// TestCodeReview_RegistersReleaseScopingFlags asserts the five parameters that
// were reported unreachable are present on the generated subcommand, with the
// right kinds.
func TestCodeReview_RegistersReleaseScopingFlags(t *testing.T) {
	root := registerCloudShapedCode(t, &fakeTransport{})
	code := childByName(root, "code")
	if code == nil {
		t.Fatal("missing code command")
	}
	review := childByName(code, "review")
	if review == nil {
		t.Fatal("missing code review subcommand")
	}
	for _, name := range []string{"release-id", "project-id", "format"} {
		flag := review.Flags().Lookup(name)
		if flag == nil {
			t.Fatalf("code review missing --%s", name)
		}
		if flag.Value.Type() != "string" {
			t.Fatalf("--%s kind = %s, want string", name, flag.Value.Type())
		}
	}
	for _, name := range []string{"auto-create-tasks", "force"} {
		flag := review.Flags().Lookup(name)
		if flag == nil {
			t.Fatalf("code review missing --%s", name)
		}
		if flag.Value.Type() != "bool" {
			t.Fatalf("--%s kind = %s, want bool", name, flag.Value.Type())
		}
	}
}

// TestCodeReview_RoutesReleaseIDToTheWire asserts the value actually reaches
// the plugin. A registered flag whose value is dropped between cobra and the
// transport would satisfy the test above and still record no release-scoped
// evidence, which is the failure this whole change exists to prevent.
func TestCodeReview_RoutesReleaseIDToTheWire(t *testing.T) {
	var captured map[string]any
	transport := &fakeTransport{send: func(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
		envelope := decodeToolEnvelope(t, req.Params)
		captured = envelope.Arguments
		raw, _ := json.Marshal(envelope.Arguments)
		return &plugin.Response{Type: plugin.TypeResponse, Result: raw, RequestID: req.RequestID}, nil
	}}
	root := registerCloudShapedCode(t, transport)

	stdout, stderr, err := executeCommand(t, root,
		"code", "review",
		"--review-kind", "release",
		"--release-id", "REL-42",
		"--code-files", "internal/cli/root.go",
		"--guidance", "release-scoped review",
		"--root", "/tmp/worktree",
	)
	if err != nil {
		t.Fatalf("execute: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
	}
	if captured == nil {
		t.Fatal("no request captured")
	}
	if got := captured["action"]; got != "review" {
		t.Fatalf("action = %v, want review; captured=%#v", got, captured)
	}
	if got := captured["release_id"]; got != "REL-42" {
		t.Fatalf("release_id = %v, want REL-42; captured=%#v", got, captured)
	}
	if got := captured["review_kind"]; got != "release" {
		t.Fatalf("review_kind = %v, want release", got)
	}
	// Negative control on the same instrument: a parameter the command was NOT
	// given must be absent, so the assertion above is reading the flag's value
	// rather than a populated-by-default envelope.
	if _, present := captured["project_id"]; present {
		t.Fatalf("project_id present without being passed; captured=%#v", captured)
	}
}
