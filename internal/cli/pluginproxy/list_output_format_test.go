package pluginproxy

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

func TestListOutputFormatWithComplexInput(t *testing.T) {
	bt := identityTool(`{"items":[{"name":"one"}], "count":1}`)
	bt.Schema = listSchema()
	props := schemaProperties(bt.Schema)
	props["action"] = map[string]any{"type": "string", "enum": []any{"list", "inspect"}}
	props["filter"] = map[string]any{"type": "object"}

	t.Run("default table", func(t *testing.T) {
		got, _, err := runListFormatFixture(t, bt, "list")
		if err != nil || json.Valid([]byte(got)) || !strings.Contains(got, "name") || !strings.Contains(got, "one") {
			t.Fatalf("expected a table, got %q, err=%v", got, err)
		}
	})
	t.Run("raw JSON with identity", func(t *testing.T) {
		want, _, err := runListFormatFixture(t, bt, "inspect")
		if err != nil {
			t.Fatal(err)
		}
		assertOutputIdentity(t, []byte(want))
		got, stderr, err := runListFormatFixture(t, bt, "list", "--json", `{"filter":{"name":"one"}}`, "--output-format", "json")
		if err != nil || got != want || stderr != "" {
			t.Fatalf("expected passthrough %q, got %q, stderr=%s, err=%v", want, got, stderr, err)
		}
		transport := bt.Transport.(*fakeTransport)
		var req struct{ Arguments map[string]any }
		wantArgs := map[string]any{"action": "list", "filter": map[string]any{"name": "one"}}
		if err := json.Unmarshal(transport.lastReq.Params, &req); err != nil || !reflect.DeepEqual(req.Arguments, wantArgs) {
			t.Fatalf("expected plugin arguments %v, got %v, err=%v", wantArgs, req.Arguments, err)
		}
	})
	t.Run("help", func(t *testing.T) {
		got, _, err := runListFormatFixture(t, bt, "list", "--help")
		if err != nil || !strings.Contains(got, "--output-format") || !strings.Contains(got, "json or table") {
			t.Fatalf("expected selector in help, got %q, err=%v", got, err)
		}
	})
	t.Run("schema alias cannot shadow selector", func(t *testing.T) {
		props["status"].(map[string]any)["x-weft-cli-aliases"] = []any{"output_format"}
		got, stderr, err := runListFormatFixture(t, bt, "list", "--output-format=json")
		if err != nil || stderr != "" || !json.Valid([]byte(got)) {
			t.Fatalf("expected JSON, got %q, stderr=%s, err=%v", got, stderr, err)
		}
	})
}

func TestListOutputFormatWithBooleanJSON(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    []string
		json    bool
		message string
	}{
		{name: "legacy JSON", args: []string{"--json"}, json: true},
		{name: "selector only", args: []string{"--output-format=json"}, json: true},
		{name: "agree on JSON", args: []string{"--output-format=json", "--json"}, json: true},
		{name: "agree on table", args: []string{"--json=false", "--output-format=table"}},
		{name: "conflict with true", args: []string{"--json", "--output-format=table"}, message: "conflicts with --json"},
		{name: "conflict with false", args: []string{"--output-format=json", "--json=false"}, message: "conflicts with --json"},
		{name: "invalid value", args: []string{"--output-format=yaml"}, message: "must be json or table"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bt := identityTool(`{"items":[{"name":"one"}]}`)
			bt.Schema = listSchema()
			stdout, stderr, err := runListFormatFixture(t, bt, "list", tc.args...)
			if tc.message != "" {
				if err == nil || !strings.Contains(err.Error(), tc.message) || !strings.Contains(stderr, "INVALID_PARAMS") ||
					stdout != "" || bt.Transport.(*fakeTransport).lastReq != nil {
					t.Fatalf("expected usage error %q before dispatch, got stdout=%q stderr=%q err=%v", tc.message, stdout, stderr, err)
				}
				return
			}
			if err != nil || stderr != "" || json.Valid([]byte(stdout)) != tc.json || !strings.Contains(stdout, "one") {
				t.Fatalf("unexpected output stdout=%q stderr=%q err=%v", stdout, stderr, err)
			}
		})
	}
}

func runListFormatFixture(t *testing.T, bt app.ActiveBundleTool, action string, args ...string) (string, string, error) {
	t.Helper()
	bt.Name = "list-format-probe"
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	defer Reset(root)
	if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
		t.Fatal(err)
	}
	return executeCommand(t, root, append([]string{bt.Name, action}, args...)...)
}

func TestReadJSONQualifiedActions(t *testing.T) {
	for _, action := range []string{"get_by_name", "search-fixtures", "list_recent"} {
		t.Run(action, func(t *testing.T) {
			bt := identityTool(`{"items":[{"name":"one"}],"pagination":{"offset":3,"count":1,"has_more":true}}`)
			bt.Schema = map[string]any{"properties": map[string]any{
				"action": map[string]any{"type": "string", "enum": []any{action}},
				"output": map[string]any{"type": "string"},
			}}
			out, stderr, err := runListFormatFixture(t, bt, action, "--output", "provider-setting", "--output-format", "json")
			if err != nil || !json.Valid([]byte(out)) {
				t.Fatalf("expected JSON: stdout=%q stderr=%q err=%v", out, stderr, err)
			}
			assertOutputIdentity(t, []byte(out))
			if strings.Contains(stderr, "--offset 4") != !strings.HasPrefix(action, "get") {
				t.Fatalf("unexpected pagination stderr %q", stderr)
			}
			var request struct{ Arguments map[string]any }
			transport := bt.Transport.(*fakeTransport)
			if err := json.Unmarshal(transport.lastReq.Params, &request); err != nil ||
				!reflect.DeepEqual(request.Arguments, map[string]any{"action": action, "output": "provider-setting"}) {
				t.Fatalf("unexpected provider arguments %v (%v)", request.Arguments, err)
			}
		})
	}
}

func TestReadJSONBareTool(t *testing.T) {
	bt := identityTool(`{"ok":true}`)
	bt.Name = "search"
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	defer Reset(root)
	if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
		t.Fatal(err)
	}
	out, stderr, err := executeCommand(t, root, "search", "--output-format", "json")
	if err != nil || !json.Valid([]byte(out)) || stderr != "" {
		t.Fatalf("expected JSON from bare tool: stdout=%q stderr=%q err=%v", out, stderr, err)
	}
	assertOutputIdentity(t, []byte(out))
}
