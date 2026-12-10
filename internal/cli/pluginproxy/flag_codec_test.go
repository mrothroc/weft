package pluginproxy

import (
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/plugin"
)

func TestFlagCodec_TypeMapping(t *testing.T) {
	cmd := &cobra.Command{Use: "probe"}
	bindSchemaFlags(cmd, map[string]any{
		"properties": map[string]any{
			"text":    map[string]any{"type": "string"},
			"enabled": map[string]any{"type": "boolean"},
			"count":   map[string]any{"type": "integer"},
			"ratio":   map[string]any{"type": "number"},
			"payload": map[string]any{"type": "object"},
			"items":   map[string]any{"type": "array"},
		},
	})

	for name, want := range map[string]string{
		"text":    "string",
		"enabled": "bool",
		"count":   "int",
		"ratio":   "float64",
		"json":    "string",
	} {
		flag := cmd.Flags().Lookup(name)
		if flag == nil {
			t.Fatalf("missing flag %q", name)
		}
		if got := flag.Value.Type(); got != want {
			t.Fatalf("flag %q type = %q, want %q", name, got, want)
		}
	}
}

func TestFlagCodec_KebabCase(t *testing.T) {
	for input, want := range map[string]string{
		"project_id": "project-id",
		"camelCase":  "camel-case",
		"HTTPMode":   "http-mode",
		"two words":  "two-words",
	} {
		if got := plugin.ToolCLIFlagName(input); got != want {
			t.Fatalf("plugin.ToolCLIFlagName(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestFlagCodec_StringOrArray(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"string flag", []string{"--options", "a,b"}, `"a,b"`},
		{"array via JSON", []string{"--json", `{"options":["a","b"]}`}, `["a","b"]`},
		{"string flag wins", []string{"--options", "a,b", "--json", `{"options":["c"]}`}, `"a,b"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := &fakeTransport{}
			cmd := buildToolCommand(testTool(map[string]any{"properties": map[string]any{
				"options": map[string]any{"type": []any{"array", "string"}, "items": map[string]any{"type": "string"}},
			}}, transport))
			if _, _, err := executeCommand(t, cmd, tc.args...); err != nil {
				t.Fatal(err)
			}
			params := requireProtocolJSON(t, transport.lastReq.Params)
			args := requireProtocolJSON(t, params["arguments"])
			if got := string(args["options"]); got != tc.want {
				t.Fatalf("options = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestFlagCodec_RawJSONPassthrough(t *testing.T) {
	transport := &fakeTransport{}
	cmd := buildToolCommand(testTool(map[string]any{
		"properties": map[string]any{
			"payload": map[string]any{"type": "object"},
			"items":   map[string]any{"type": "array"},
		},
	}, transport))

	_, _, err := executeCommand(t, cmd, "--json", `{"payload":{"x":"y"},"items":[1,2]}`)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	params := requireProtocolJSON(t, transport.lastReq.Params)
	var args map[string]any
	if err := json.Unmarshal(params["arguments"], &args); err != nil {
		t.Fatalf("unmarshal arguments: %v", err)
	}
	if payload := args["payload"].(map[string]any); payload["x"] != "y" {
		t.Fatalf("payload = %#v", args["payload"])
	}
	if items := args["items"].([]any); len(items) != 2 {
		t.Fatalf("items = %#v", args["items"])
	}
}

func TestFlagCodec_IgnoresAction(t *testing.T) {
	cmd := &cobra.Command{Use: "probe"}
	bindSchemaFlags(cmd, actionSchema())
	if flag := cmd.Flags().Lookup("action"); flag != nil {
		t.Fatalf("action flag should not be exposed")
	}
}

// TestFlagCodec_ExplicitFlagWinsOverJSON locks in the
// precedence fix introduced by an earlier change. The previous implementation
// merged --json last so any key present in both the explicit flag set
// AND the JSON blob took the JSON value, silently clobbering scripts
// that templated --json from one source and overrode a single field on
// the CLI. After the fix, explicit --flag values always win over keys
// inside --json; keys present only in --json still pass through.
func TestFlagCodec_ExplicitFlagWinsOverJSON(t *testing.T) {
	transport := &fakeTransport{}
	cmd := buildToolCommand(testTool(map[string]any{
		"properties": map[string]any{
			"foo":     map[string]any{"type": "string"},
			"bar":     map[string]any{"type": "string"},
			"payload": map[string]any{"type": "object"},
		},
	}, transport))

	// `--foo bar` should win over the `foo:"baz"` inside --json.
	// `bar` is set only in --json so it should pass through.
	// `payload` is JSON-only so it should pass through too.
	_, _, err := executeCommand(t, cmd,
		"--foo", "bar",
		"--json", `{"foo":"baz","bar":"qux","payload":{"x":"y"}}`,
	)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	params := requireProtocolJSON(t, transport.lastReq.Params)
	var args map[string]any
	if err := json.Unmarshal(params["arguments"], &args); err != nil {
		t.Fatalf("unmarshal arguments: %v", err)
	}
	if got := args["foo"]; got != "bar" {
		t.Fatalf("explicit --foo lost to --json; got=%v want=bar", got)
	}
	if got := args["bar"]; got != "qux" {
		t.Fatalf("json-only key did not pass through; got=%v want=qux", got)
	}
	payload, ok := args["payload"].(map[string]any)
	if !ok {
		t.Fatalf("payload missing or wrong type: %#v", args["payload"])
	}
	if payload["x"] != "y" {
		t.Fatalf("payload contents wrong: %#v", payload)
	}
}

// TestFlagCodec_KebabCollisionSurfaced verifies that when two distinct
// schema properties collapse to the same kebab-case flag name, the
// collision is detected (the later property is dropped rather than
// silently overwriting the first) and a Warn is emitted. We assert the
// behavioral side-effect — only ONE flag is registered for the colliding
// name — which is the observable proof the codec noticed the collision.
func TestFlagCodec_KebabCollisionSurfaced(t *testing.T) {
	var buf strings.Builder
	prior := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	defer slog.SetDefault(prior)

	cmd := &cobra.Command{Use: "probe"}
	// "project_id" and "project id" (space) both kebab to "project-id".
	bindings := bindSchemaFlags(cmd, map[string]any{
		"properties": map[string]any{
			"project_id": map[string]any{"type": "string"},
			"project id": map[string]any{"type": "string"},
		},
	})

	if flag := cmd.Flags().Lookup("project-id"); flag == nil {
		t.Fatal("expected a single project-id flag to be registered")
	}
	collisions := 0
	for _, b := range bindings {
		if b.name == "project-id" {
			collisions++
		}
	}
	if collisions != 1 {
		t.Fatalf("expected exactly 1 binding for project-id, got %d", collisions)
	}
	if !strings.Contains(buf.String(), "collision") {
		t.Fatalf("expected a Warn about the kebab-case collision, got: %q", buf.String())
	}
}

// TestFlagCodec_ComplexPropertyHasOwnFlag verifies an object property is
// exposed via its OWN per-property flag (--metadata) in addition to the
// shared --json catch-all, and that the per-property flag's JSON value is
// bound to the named property.
func TestFlagCodec_ComplexPropertyHasOwnFlag(t *testing.T) {
	cmd := &cobra.Command{Use: "probe"}
	bindSchemaFlags(cmd, map[string]any{
		"properties": map[string]any{
			"metadata": map[string]any{"type": "object"},
		},
	})

	if flag := cmd.Flags().Lookup("metadata"); flag == nil {
		t.Fatal("expected a per-property --metadata flag")
	}
	if flag := cmd.Flags().Lookup("json"); flag == nil {
		t.Fatal("expected the shared --json catch-all to still exist")
	}

	// End-to-end: the per-property flag's JSON value lands under the
	// property in the dispatched arguments.
	transport := &fakeTransport{}
	tcmd := buildToolCommand(testTool(map[string]any{
		"properties": map[string]any{
			"metadata": map[string]any{"type": "object"},
		},
	}, transport))
	if flag := tcmd.Flags().Lookup("metadata"); flag == nil {
		t.Fatal("expected --metadata flag on the built tool command")
	}
	_, _, err := executeCommand(t, tcmd, "--metadata", `{"k":"v"}`)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	params := requireProtocolJSON(t, transport.lastReq.Params)
	var args map[string]any
	if err := json.Unmarshal(params["arguments"], &args); err != nil {
		t.Fatalf("unmarshal arguments: %v", err)
	}
	meta, ok := args["metadata"].(map[string]any)
	if !ok {
		t.Fatalf("metadata missing or wrong type: %#v", args["metadata"])
	}
	if meta["k"] != "v" {
		t.Fatalf("metadata contents wrong: %#v", meta)
	}
}

// TestFlagCodec_ComplexFlagWinsOverJSON locks in that an explicit
// per-property complex flag (--metadata) wins WHOLESALE over the same key
// inside --json: --json must not deep-merge its keys into the explicitly
// supplied object, mirroring the explicit-wins precedence for scalar flags.
func TestFlagCodec_ComplexFlagWinsOverJSON(t *testing.T) {
	transport := &fakeTransport{}
	cmd := buildToolCommand(testTool(map[string]any{
		"properties": map[string]any{
			"metadata": map[string]any{"type": "object"},
		},
	}, transport))

	_, _, err := executeCommand(t, cmd,
		"--metadata", `{"a":"1"}`,
		"--json", `{"metadata":{"a":"2","b":"3"}}`,
	)
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	params := requireProtocolJSON(t, transport.lastReq.Params)
	var args map[string]any
	if err := json.Unmarshal(params["arguments"], &args); err != nil {
		t.Fatalf("unmarshal arguments: %v", err)
	}
	meta, ok := args["metadata"].(map[string]any)
	if !ok {
		t.Fatalf("metadata missing or wrong type: %#v", args["metadata"])
	}
	if meta["a"] != "1" {
		t.Fatalf("explicit --metadata lost to --json; a=%v want 1", meta["a"])
	}
	if _, leaked := meta["b"]; leaked {
		t.Fatalf("--json deep-merged into explicit --metadata; got %#v", meta)
	}
}

// TestFlagCodec_RequiredComplexSatisfiableViaJSON verifies a required
// object/array property is NOT forced through its own per-property flag:
// supplying it via the shared --json catch-all must still succeed (the
// per-property flag supplements, it does not become mandatory).
func TestFlagCodec_RequiredComplexSatisfiableViaJSON(t *testing.T) {
	transport := &fakeTransport{}
	cmd := buildToolCommand(testTool(map[string]any{
		"properties": map[string]any{
			"metadata": map[string]any{"type": "object"},
		},
		"required": []any{"metadata"},
	}, transport))

	// No --metadata flag; satisfy the required field purely via --json.
	_, _, err := executeCommand(t, cmd, "--json", `{"metadata":{"k":"v"}}`)
	if err != nil {
		t.Fatalf("required complex field could not be satisfied via --json: %v", err)
	}
	params := requireProtocolJSON(t, transport.lastReq.Params)
	var args map[string]any
	if err := json.Unmarshal(params["arguments"], &args); err != nil {
		t.Fatalf("unmarshal arguments: %v", err)
	}
	meta, ok := args["metadata"].(map[string]any)
	if !ok || meta["k"] != "v" {
		t.Fatalf("metadata not passed through via --json: %#v", args["metadata"])
	}
}

func TestFlagCodec_UnknownTypeFallsBackToString(t *testing.T) {
	cmd := &cobra.Command{Use: "probe"}
	bindSchemaFlags(cmd, map[string]any{
		"properties": map[string]any{
			"mystery": map[string]any{"type": "opaque"},
		},
	})
	flag := cmd.Flags().Lookup("mystery")
	if flag == nil {
		t.Fatal("missing mystery flag")
	}
	if got := flag.Value.Type(); got != "string" {
		t.Fatalf("unknown type flag = %q, want string", got)
	}
}
