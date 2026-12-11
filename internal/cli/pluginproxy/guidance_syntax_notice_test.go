package pluginproxy

import (
	"bytes"
	"encoding/json"
	"os/exec"
	"reflect"
	"strings"
	"testing"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
)

const guidanceSyntaxNoticeFragment = "pattern_guidance commands use MCP tool syntax"
const guidanceFixtureCommand = "guide-target create --project-id p1"

func registerGuidanceFixture(t *testing.T, response string) (*cobra.Command, app.ActiveBundleTool, *fakeTransport) {
	t.Helper()
	const schemaJSON = `{
		"type":"object",
		"oneOf":[
			{"properties":{
				"action":{"const":"create"},
				"projectId":{"type":"string"},
				"item_id":{"type":"string","x-weft-cli-aliases":["id"]},
				"message":{"type":"string"},
				"enabled":{"type":"boolean"},
				"count":{"type":"integer"},
				"summary":{"type":"string"},
				"metadata":{"type":"object"},
				"filter":{"type":"object","properties":{"group":{"type":"string"}}},
				"group":{"type":"string"},
				"optionKey":{"type":"string"},
				"option_key":{"type":"string"}
			},"required":["action","projectId"]},
			{"properties":{"action":{"const":"list"},"scope_id":{"type":"string"}}},
			{"properties":{"action":{"const":"hidden"}}}
		]
	}`
	var schema map[string]any
	if err := json.Unmarshal([]byte(schemaJSON), &schema); err != nil {
		t.Fatal(err)
	}
	source := identityTool(response)
	source.Name = "guide-source"
	source.Schema = map[string]any{"properties": map[string]any{
		"action": map[string]any{"enum": []string{"get", "list"}},
	}}
	transport := &fakeTransport{}
	target := testTool(mcp.FlattenPluginSchema(schema), transport)
	target.Name = "guide-target"
	target.PositionalID = "scope_id"
	target.ActionSchemas = mcp.ActionSchemasByName(schema)
	stub := target
	stub.Name, stub.Transport = "guide-stub", nil

	root := &cobra.Command{Use: "weft"}
	host := &cobra.Command{Use: target.Name}
	host.AddCommand(&cobra.Command{Use: "hidden", Run: func(*cobra.Command, []string) {}})
	root.AddCommand(host)
	t.Cleanup(func() { Reset(root) })
	if err := Register(root, []app.ActiveBundleTool{source, target, stub}); err != nil {
		t.Fatal(err)
	}
	return root, source, transport
}

func guidanceOutput(t *testing.T, raw string) (string, string) {
	t.Helper()
	root, _, _ := registerGuidanceFixture(t, raw)
	out, stderr, err := executeCommand(t, root, "guide-source", "get")
	if err != nil {
		t.Fatalf("guide-source get: %v (%s)", err, stderr)
	}
	return out, stderr
}

func guidanceCommands(t *testing.T, out string) []string {
	t.Helper()
	var payload struct {
		Guidance struct {
			Actions []struct{ Command string } `json:"required_actions"`
		} `json:"pattern_guidance"`
	}
	if err := json.Unmarshal([]byte(out), &payload); err != nil {
		t.Fatalf("decode CLI result: %v", err)
	}
	var commands []string
	for _, action := range payload.Guidance.Actions {
		commands = append(commands, action.Command)
	}
	return commands
}

func guidanceObject(t *testing.T, commands ...string) string {
	t.Helper()
	actions := make([]map[string]string, 0, len(commands))
	for _, command := range commands {
		actions = append(actions, map[string]string{"command": command, "description": "Create an item."})
	}
	raw, err := json.Marshal(map[string]any{"pattern_guidance": map[string]any{"required_actions": actions}})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestPatternGuidanceRendersBoundFlags(t *testing.T) {
	const message = `Two words, an apostrophe ' and $(printf incorrect) --x="yes"`
	literal, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	raw := guidanceObject(t,
		"guide-target action=create projectId=p1 item_id=item-1 enabled=false message="+string(literal)+` metadata={"n":1}`,
		`guide-target action=create projectId=p1 count=<progress> summary="<completion summary>"`,
		"guide-target action=list scope_id=-s1")
	root, _, transport := registerGuidanceFixture(t, raw)
	out, stderr, err := executeCommand(t, root, "guide-source", "get")
	if err != nil {
		t.Fatalf("guide-source get: %v (%s)", err, stderr)
	}
	commands := guidanceCommands(t, out)
	if len(commands) != 3 || !strings.HasPrefix(commands[0], "weft "+guidanceFixtureCommand+" ") {
		t.Fatalf("expected a command using the bound --project-id flag, got %q", commands)
	}
	const template = "weft " + guidanceFixtureCommand + " --count '<progress>' --summary '<completion summary>'"
	if commands[1] != template {
		t.Errorf("placeholder command = %q, want %q", commands[1], template)
	}
	if want := "weft guide-target list --scope-id=-s1"; commands[2] != want {
		t.Errorf("list command = %q, want %q", commands[2], want)
	}

	// The shell function captures argv without executing weft or any provider.
	script := "weft() { printf '%s\\000' \"$@\"; }\n" + commands[0]
	captured, err := exec.Command("/bin/sh", "-c", script).Output()
	if err != nil {
		t.Fatalf("read rendered shell words: %v", err)
	}
	argv := strings.Split(strings.TrimSuffix(string(captured), "\x00"), "\x00")
	if _, stderr, err := executeCommand(t, root, argv...); err != nil {
		t.Fatalf("rendered command refused: %v (%s)", err, stderr)
	}
	var request struct {
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal(transport.lastReq.Params, &request); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"action": "create", "projectId": "p1", "item_id": "item-1", "enabled": false,
		"message": message, "metadata": map[string]any{"n": float64(1)},
	}
	if !reflect.DeepEqual(request.Arguments, want) {
		t.Errorf("rendered argv changed arguments: got %#v, want %#v", request.Arguments, want)
	}
}

func TestPatternGuidanceMCPResponseBytes(t *testing.T) {
	const input = `{ "n":1.120e2, "x":"\u0061", "pattern_guidance": { "required_actions": [{"command" : "guide-target action=create projectId=p1"}] } }`
	const want = `{"_meta":{"serving_plugin":{"id":"owner","origin":"project","version":"2.3"}},"content":[{"type":"text","text":"{ \"n\":1.120e2, \"x\":\"\\u0061\", \"pattern_guidance\": { \"required_actions\": [{\"command\" : \"guide-target action=create projectId=p1\"}] } }"}]}`
	root, source, _ := registerGuidanceFixture(t, input)
	proxy := mcp.NewPluginProxyTool(source.Name, source.Description, source.Schema, source.Transport, source.Component, source.Timeout, mcp.WithServingIdentity(source.ServingIdentity))
	var req gomcp.CallToolRequest
	req.Params.Arguments = map[string]any{"action": "get"}
	result, err := proxy.Handle(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, []byte(want)) {
		t.Errorf("MCP result bytes changed\n got: %s\nwant: %s", got, want)
	}
	out, _, err := executeCommand(t, root, "guide-source", "get")
	if err != nil {
		t.Fatal(err)
	}
	if commands := guidanceCommands(t, out); !reflect.DeepEqual(commands, []string{"weft " + guidanceFixtureCommand}) {
		t.Errorf("same payload did not translate on CLI: %q", commands)
	}
}

func TestPatternGuidanceKeepsUnmappedActions(t *testing.T) {
	for name, unmapped := range map[string]string{
		"other action's positional key": "guide-target action=create projectId=p1 scope_id=s1",
		"CLI alias only":                "guide-target action=create projectId=p1 id=item-1",
		"colliding flag":                "guide-target action=create projectId=p1 option_key=small",
		"reparented key":                "guide-target action=create projectId=p1 group=small",
		"missing required input":        "guide-target action=create message=oops",
		"unregistered action":           "guide-target action=remove projectId=p1",
		"unknown tool":                  "guide-absent action=create projectId=p1",
		"static collision":              "guide-target action=hidden",
		"bootstrap stub":                "guide-stub action=create projectId=p1",
		"malformed value":               `guide-target action=create projectId=p1 message="no end`,
		"raw shell operator":            "guide-target action=create projectId=p1 message=a;b",
		"duplicate key":                 "guide-target action=create projectId=p1 projectId=p2",
		"invalid typed value":           "guide-target action=create projectId=p1 count=many",
	} {
		t.Run(name, func(t *testing.T) {
			out, stderr := guidanceOutput(t, guidanceObject(t, "guide-target action=create projectId=p1", unmapped))
			want := []string{"weft " + guidanceFixtureCommand, unmapped}
			got := guidanceCommands(t, out)
			if len(got) != 2 || got[1] != unmapped {
				t.Fatalf("unmapped action changed: got %q, want %q", got, unmapped)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("mapped sibling did not translate: got %q, want %q", got, want)
			}
			if strings.Count(stderr, guidanceSyntaxNoticeFragment) != 1 {
				t.Errorf("expected a single MCP notice, got %q", stderr)
			}
		})
	}
}

func TestPatternGuidanceNoticeForUnmappedAction(t *testing.T) {
	const input = `{ "pattern_guidance": { "guidance":"Continue.", "required_actions":[{"command":"guide-target action=create projectId=p1 \u0075nknown=value"}] } }`
	out, stderr := guidanceOutput(t, input)
	if !strings.Contains(out, `"command":"guide-target action=create projectId=p1 \u0075nknown=value"`) {
		t.Errorf("fallback command bytes changed: %q", out)
	}
	if strings.Count(stderr, guidanceSyntaxNoticeFragment) != 1 {
		t.Errorf("expected a single MCP notice for unmapped action, got %q", stderr)
	}
}

func TestPatternGuidanceNoticeForMCPInProse(t *testing.T) {
	for name, raw := range map[string]string{
		"empty actions": `{"pattern_guidance":{"guidance":"Optional (guide-target action=list).","required_actions":[]}}`,
		"description":   `{"pattern_guidance":{"guidance":"Optional.","required_actions":[{"command":"guide-target action=create projectId=p1","description":"See (guide-target action=list)."}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			out, stderr := guidanceOutput(t, raw)
			want := strings.Replace(raw, "guide-target action=create projectId=p1", "weft "+guidanceFixtureCommand, 1)
			if !strings.HasPrefix(out, strings.TrimSuffix(want, "}")) {
				t.Errorf("expected translated action and preserved prose, got %q", out)
			}
			if strings.Count(stderr, guidanceSyntaxNoticeFragment) != 1 {
				t.Errorf("expected a single MCP notice for prose, got %q", stderr)
			}
		})
	}
}

func TestPatternGuidanceSkipsNoticeForCLIOutput(t *testing.T) {
	for name, raw := range map[string]string{
		"all mappable":   `{"pattern_guidance":{"guidance":"Done (action= is a selector).","required_actions":[{"command":"guide-target action=create projectId=p1"},{"command":"weft guide-target list"},{"command":""}]}}`,
		"CLI and manual": guidanceObject(t, "weft guide-target create --project-id p1", ""),
		"workflow":       `{"workflow_guidance":{"required_actions":["guide-target action=list"]}}`,
		"unrelated":      `{"body":"guide-target action=list"}`,
		"no actions":     `{"pattern_guidance":{"required_actions":null}}`,
		"array":          `[{"pattern_guidance":{"required_actions":[{"command":"guide-target action=list"}]}}]`,
		"JSONL":          "{\"pattern_guidance\":{\"guidance\":\"guide-target action=list\"}}\n{}",
		"prose":          "plain text guide-target action=list",
	} {
		t.Run(name, func(t *testing.T) {
			_, stderr := guidanceOutput(t, raw)
			if strings.Contains(stderr, guidanceSyntaxNoticeFragment) {
				t.Errorf("unexpected MCP notice: %q", stderr)
			}
		})
	}
}

func TestPatternGuidanceReplacesOnlyCommandToken(t *testing.T) {
	const old = `"guide-target action=create projectId=p1"`
	const newCommand = `"weft guide-target create --project-id p1"`
	const body = ` { "n":1.20e4, "copy":` + old + `, "pattern_\u0067uidance":{
		"required_actions": [ {"copy":` + old + `, "co\u006dmand"
			:     ` + old + ` } ] }, "x":"\u003c" } ` + "\r\n"
	const meta = `,"_meta":{"serving_plugin":{"id":"owner","origin":"project","version":"2.3"}}`
	expected := strings.Replace(body, ":     "+old, ":     "+newCommand, 1)
	expected = strings.Replace(expected, `"x":"\u003c"`, `"x":"\u003c"`+meta, 1)
	for _, view := range []string{"default", "explicit JSON", "CLI control", "table fallback", "rendered table"} {
		t.Run(view, func(t *testing.T) {
			raw, want := body, expected+"\n"
			args := []string{"guide-source", "get"}
			switch view {
			case "explicit JSON":
				args = append(args, "--output-format", "json")
			case "CLI control":
				wrapped, err := json.Marshal(map[string]any{"_weft_cli": map[string]string{"stdout": raw, "stderr": "provider message"}})
				if err != nil {
					t.Fatal(err)
				}
				raw, want = string(wrapped), expected
			case "table fallback":
				args[1] = "list"
			case "rendered table":
				raw = strings.Replace(raw, `{ "n":`, `{ "items":[{"name":"row"}], "n":`, 1)
				args[1] = "list"
			}
			root, _, _ := registerGuidanceFixture(t, raw)
			out, stderr, err := executeCommand(t, root, args...)
			if err != nil {
				t.Fatal(err)
			}
			if view == "rendered table" {
				if !strings.Contains(out, "row") || strings.Contains(out, "pattern_guidance") {
					t.Fatalf("expected list table, got %q", out)
				}
			} else if out != want {
				t.Errorf("stdout token substitution changed other bytes or was missing\n got: %q\nwant: %q", out, want)
			}
			if strings.Contains(stderr, guidanceSyntaxNoticeFragment) {
				t.Errorf("unexpected MCP notice: %q", stderr)
			}
			if view == "CLI control" && stderr != "provider message" {
				t.Errorf("plugin stderr changed: %q", stderr)
			}
		})
	}
}

func TestPatternGuidanceKeepsAmbiguousJSONPath(t *testing.T) {
	const raw = `{"pattern_guidance":{"required_actions":[{"command":"guide-target action=list","co\u006dmand":"guide-target action=create projectId=p1"}]}}`
	out, stderr := guidanceOutput(t, raw)
	if !strings.HasPrefix(out, strings.TrimSuffix(raw, "}")) {
		t.Errorf("changed ambiguous command path: %s", out)
	}
	if strings.Count(stderr, guidanceSyntaxNoticeFragment) != 1 {
		t.Errorf("expected a single MCP notice for retained commands, got %q", stderr)
	}
}
