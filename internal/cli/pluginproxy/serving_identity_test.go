package pluginproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/plugin"
)

func identityTool(raw string) app.ActiveBundleTool {
	bt := testTool(bareSchema(), &fakeTransport{resp: &plugin.Response{Result: json.RawMessage(raw)}})
	bt.ServingIdentity = plugin.ServingPluginIdentity{ID: "owner", Origin: "project", Version: "2.3"}
	return bt
}
func assertOutputIdentity(t *testing.T, raw []byte) {
	t.Helper()
	var o struct {
		Meta struct {
			Serving map[string]string `json:"serving_plugin"`
		} `json:"_meta"`
	}
	if e := json.Unmarshal(raw, &o); e != nil {
		t.Fatal(e)
	}
	if o.Meta.Serving["id"] != "owner" || o.Meta.Serving["origin"] != "project" || o.Meta.Serving["version"] != "2.3" {
		t.Fatalf("missing serving identity: %s", raw)
	}
}
func TestPluginJSONPassthroughObject(t *testing.T) {
	var out, err bytes.Buffer
	e := dispatch(context.Background(), identityTool(`{"n":9007199254740993}`), nil, &out, &err)
	if e != nil {
		t.Fatal(e)
	}
	assertOutputIdentity(t, out.Bytes())
	if !strings.Contains(out.String(), "9007199254740993") {
		t.Fatal("number changed")
	}
}
func TestPluginJSONPassthroughArray(t *testing.T) { checkUnchangedPayload(t, `[{"_meta":true}]`) }
func TestPluginJSONPassthroughScalar(t *testing.T) {
	for _, raw := range []string{`"hello"`, `9007199254740993`, `true`, `null`} {
		t.Run(raw, func(t *testing.T) { checkUnchangedPayload(t, raw) })
	}
}
func checkUnchangedPayload(t *testing.T, raw string) {
	t.Helper()
	var out, err bytes.Buffer
	if e := dispatch(context.Background(), identityTool(raw), nil, &out, &err); e != nil {
		t.Fatal(e)
	}
	if out.String() != raw+"\n" {
		t.Fatalf("payload changed: %s", out.String())
	}
}
func TestPluginJSONPassthroughRejectsMetaCollision(t *testing.T) {
	for _, raw := range []string{`{"_meta":null}`, `{"_meta":{}}`, `{"_meta":{"x":1}}`, `{"_m\u0065ta":null}`} {
		t.Run(raw, func(t *testing.T) {
			var out, err bytes.Buffer
			e := dispatch(context.Background(), identityTool(raw), nil, &out, &err)
			if e == nil || out.Len() != 0 || !strings.Contains(err.String(), "PLUGIN_RESULT_META_COLLISION") {
				t.Fatalf("collision accepted: err=%v stdout=%s stderr=%s", e, &out, &err)
			}
		})
	}
}
func TestPluginJSONPassthroughListViews(t *testing.T) {
	for _, raw := range []string{`{"items":[{"name":"one"}],"_meta":{}}`, `{"ok":true}`} {
		t.Run(raw, func(t *testing.T) {
			var out, err bytes.Buffer
			e := dispatchRendered(context.Background(), identityTool(raw), nil, &out, &err, outputTable)
			if e != nil {
				t.Fatal(e)
			}
			if strings.Contains(raw, "items") {
				if strings.Contains(out.String(), "_meta") || !strings.Contains(out.String(), "one") {
					t.Fatal(out.String())
				}
			} else {
				assertOutputIdentity(t, out.Bytes())
			}
		})
	}
}
func TestPluginJSONPassthroughErrors(t *testing.T) {
	bt := identityTool(`{}`)
	bt.Transport = &fakeTransport{err: &plugin.ProtocolError{Code: "REFUSED", Message: "no"}}
	var out, err bytes.Buffer
	if e := dispatch(context.Background(), bt, nil, &out, &err); e == nil {
		t.Fatal("expected error")
	}
	assertOutputIdentity(t, err.Bytes())
}
func TestPluginJSONPassthroughCLIControl(t *testing.T) {
	for _, collision := range []bool{false, true} {
		t.Run(map[bool]string{false: "streams", true: "collision"}[collision], func(t *testing.T) {
			control := map[string]any{"stdout": "{\"ok\":true}\n", "stderr": "{\"note\":true}\n", "exit_code": 2}
			if collision {
				control["stderr"] = "{\"_meta\":null}"
			}
			raw, _ := json.Marshal(map[string]any{"_weft_cli": control})
			var out, err bytes.Buffer
			e := dispatch(context.Background(), identityTool(string(raw)), nil, &out, &err)
			if e == nil {
				t.Fatal("expected failure")
			}
			if collision {
				if out.Len() != 0 || !strings.Contains(err.String(), "PLUGIN_RESULT_META_COLLISION") {
					t.Fatalf("collision output: %s %s", &out, &err)
				}
			} else {
				assertOutputIdentity(t, out.Bytes())
				assertOutputIdentity(t, err.Bytes())
				if e.(interface{ ExitCode() int }).ExitCode() != 2 {
					t.Fatal("exit code changed")
				}
			}
		})
	}
}

func TestPluginJSONPassthroughLiveRoute(t *testing.T) {
	for _, action := range []bool{false, true} {
		t.Run(map[bool]string{false: "bare", true: "action"}[action], func(t *testing.T) {
			root := &cobra.Command{Use: "weft"}
			var out, err bytes.Buffer
			root.SetOut(&out)
			root.SetErr(&err)
			seed := identityTool(`{}`)
			seed.Name = "identity_probe"
			seed.Transport = nil
			seed.ServingIdentity.Version = "bootstrap"
			if action {
				seed.Schema = actionSchema()
			}
			if e := Register(root, []app.ActiveBundleTool{seed}); e != nil {
				t.Fatal(e)
			}
			live := seed
			live.ServingIdentity.Version = "2.3"
			live.Transport = identityTool(`{"ok":true}`).Transport
			if e := Register(root, []app.ActiveBundleTool{live}); e != nil {
				t.Fatal(e)
			}
			args := []string{seed.Name}
			if action {
				args = append(args, "status")
			}
			root.SetArgs(args)
			if e := root.Execute(); e != nil {
				t.Fatal(e)
			}
			assertOutputIdentity(t, out.Bytes())
			if root.Commands()[0].Flags().Lookup("output") != nil {
				t.Fatal("new output flag")
			}
		})
	}
}
func TestSelectedToolServingIdentity(t *testing.T) {
	pm := plugin.NewPluginManager()
	tr := &fakeTransport{}
	bundled := &fakeTransport{}
	for _, source := range []string{plugin.SourceBundled, plugin.SourceProject} {
		name := "provider-" + source
		manifest := &plugin.Manifest{Name: name, Version: "3", Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{Name: "probe", Schema: bareSchema()}}}, Components: plugin.NewComponentMap(map[string]*plugin.Component{"storage": {Enabled: true}})}
		target := bundled
		if source == plugin.SourceProject {
			target = tr
		}
		pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{Manifest: manifest, Source: source}, target)
	}
	if _, e := pm.Reconcile(coreplugin.NewConfigSnapshot(nil, nil)); e != nil {
		t.Fatal(e)
	}
	tools := app.DedupeActiveBundleToolsByOwnerRank(app.SelectActiveBundleTools(pm))
	if len(tools) != 1 {
		t.Fatalf("tools=%+v", tools)
	}
	if got := tools[0].ServingIdentity; got != (plugin.ServingPluginIdentity{ID: "provider-project", Origin: "project", Version: "3"}) {
		t.Fatal(got)
	}
	wrapped, ok := tools[0].Transport.(interface{ Unwrap() plugin.Transport })
	if !ok || wrapped.Unwrap() != tr {
		t.Fatalf("selected transport must wrap the winning provider's transport, got %T", tools[0].Transport)
	}
	if err := dispatch(t.Context(), tools[0], nil, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if tr.lastReq == nil || bundled.lastReq != nil {
		t.Fatal("dispatch must reach only the winning provider")
	}
	stamp, err := transport.DecodeRuntimeContext(tr.lastReq.RuntimeContext)
	if err != nil {
		t.Fatal(err)
	}
	want := transport.PluginIdentity{PluginID: "provider-project", DiscoverySource: plugin.SourceProject}
	if stamp.Recipient != want || stamp.ComponentOwners["storage"] != want {
		t.Fatalf("unexpected runtime context: %+v", stamp)
	}
	// A component-free active provider can supply a unique last-resort tool.
	pm.InsertTestPlugin("fallback", &plugin.ManagedPlugin{Discovered: plugin.DiscoveredPlugin{Source: plugin.SourceInstalled, Manifest: &plugin.Manifest{Name: "fallback", Version: "4", Bundle: &plugin.Bundle{Tools: []plugin.BundleTool{{Name: "unique", Schema: bareSchema()}}}}}, Transport: tr, State: plugin.StateActive})
	found := false
	for _, tool := range app.SelectActiveBundleTools(pm) {
		if tool.Name == "unique" {
			found = true
			if tool.ServingIdentity != (plugin.ServingPluginIdentity{ID: "fallback", Origin: "installed", Version: "4"}) {
				t.Fatal(tool.ServingIdentity)
			}
		}
	}
	if !found {
		t.Fatal("no fallback")
	}
}
func TestPluginJSONPassthroughStreamExceptions(t *testing.T) {
	for _, value := range []string{"text\n", "{}\n{}\n", "[1]\n", "42\n"} {
		t.Run(value, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]any{"_weft_cli": map[string]any{"stdout": value, "stderr": value}})
			var out, err bytes.Buffer
			if e := dispatch(context.Background(), identityTool(string(raw)), nil, &out, &err); e != nil {
				t.Fatal(e)
			}
			if out.String() != value || err.String() != value {
				t.Fatalf("stream changed: %q %q", &out, &err)
			}
		})
	}
}
func TestPluginOutputFlagOwnership(t *testing.T) {
	bt := identityTool(`{}`)
	bt.Name = "selector_probe"
	bt.Schema = map[string]any{"type": "object", "properties": map[string]any{"output": map[string]any{"type": "string", "enum": []any{"json", "jsonl"}, "default": "json"}}}
	tr := &fakeTransport{}
	bt.Transport = tr
	root := &cobra.Command{Use: "weft"}
	if e := Register(root, []app.ActiveBundleTool{bt}); e != nil {
		t.Fatal(e)
	}
	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{bt.Name, "--output", "jsonl"})
	if e := root.Execute(); e != nil {
		t.Fatal(e)
	}
	var envelope struct {
		Arguments map[string]any `json:"arguments"`
	}
	_ = json.Unmarshal(tr.lastReq.Params, &envelope)
	if !reflect.DeepEqual(envelope.Arguments, map[string]any{"output": "jsonl"}) {
		t.Fatal(envelope.Arguments)
	}
	bt.Name = "filename_probe"
	bt.Schema = map[string]any{"type": "object", "properties": map[string]any{"output": map[string]any{"type": "string"}}}
	if e := Register(root, []app.ActiveBundleTool{bt}); e != nil {
		t.Fatal(e)
	}
	root.SetArgs([]string{bt.Name, "--output", "result.json"})
	if e := root.Execute(); e != nil {
		t.Fatal(e)
	}
	_ = json.Unmarshal(tr.lastReq.Params, &envelope)
	if envelope.Arguments["output"] != "result.json" {
		t.Fatal(envelope.Arguments)
	}
}
func TestCLIJSONOutputHelpLink(t *testing.T) {
	for _, schema := range []map[string]any{bareSchema(), actionSchema()} {
		bt := identityTool(`{}`)
		bt.Schema = schema
		cmd := buildToolCommand(bt)
		if len(actionEnum(schema)) > 0 {
			cmd = childByName(cmd, "status")
		}
		if !strings.Contains(cmd.Long, "docs/architecture/cli-json-output.md") {
			t.Fatal(cmd.Long)
		}
	}
}
func TestPluginJSONPassthroughListFailure(t *testing.T) {
	raw, _ := json.Marshal(map[string]any{"_weft_cli": map[string]any{"stdout": "{\"items\":[{\"name\":\"one\"}]}\n", "exit_code": 2}})
	var out, err bytes.Buffer
	e := dispatchRendered(context.Background(), identityTool(string(raw)), nil, &out, &err, outputTable)
	if e == nil {
		t.Fatal("expected failure")
	}
	assertOutputIdentity(t, out.Bytes())
	if !strings.Contains(out.String(), "items") {
		t.Fatal("failure rendered table")
	}
}
func TestPluginJSONPassthroughTimeout(t *testing.T) {
	bt := identityTool(`{}`)
	bt.Timeout = time.Millisecond
	bt.Transport = &fakeTransport{wait: true}
	var out, err bytes.Buffer
	if e := dispatch(context.Background(), bt, nil, &out, &err); e == nil {
		t.Fatal("expected timeout")
	}
	assertOutputIdentity(t, err.Bytes())
}

func TestPluginJSONPassthroughNestedMeta(t *testing.T) {
	var out, err bytes.Buffer
	if e := dispatch(context.Background(), identityTool(`{"nested":{"_meta":null}}`), nil, &out, &err); e != nil {
		t.Fatal(e)
	}
	assertOutputIdentity(t, out.Bytes())
	var payload map[string]json.RawMessage
	_ = json.Unmarshal(out.Bytes(), &payload)
	if string(payload["nested"]) != `{"_meta":null}` {
		t.Fatal("nested key changed")
	}
}
func TestPluginJSONPassthroughValidationError(t *testing.T) {
	bt := identityTool(`{}`)
	bt.Name = "validation_identity_probe"
	bt.Schema = map[string]any{"type": "object", "properties": map[string]any{"value": map[string]any{"type": "object"}}}
	root := &cobra.Command{Use: "weft"}
	var out, err bytes.Buffer
	root.SetOut(&out)
	root.SetErr(&err)
	if e := Register(root, []app.ActiveBundleTool{bt}); e != nil {
		t.Fatal(e)
	}
	root.SetArgs([]string{bt.Name, "--json", "{"})
	if e := root.Execute(); e == nil {
		t.Fatal("expected validation error")
	}
	assertOutputIdentity(t, err.Bytes())
	if out.Len() != 0 {
		t.Fatal(out.String())
	}
}

func TestPluginJSONPassthroughHostRouteUnchanged(t *testing.T) {
	bt := testTool(bareSchema(), &fakeTransport{resp: &plugin.Response{Result: json.RawMessage(`{"_meta":{"host":true}}`)}})
	bt.SourceRank = app.CoreSourceRank
	bt.OwnerPlugin = "host"
	var out, err bytes.Buffer
	if e := dispatch(context.Background(), bt, nil, &out, &err); e != nil {
		t.Fatal(e)
	}
	if out.String() != `{"_meta":{"host":true}}`+"\n" {
		t.Fatal(out.String())
	}
}

func TestPluginJSONPassthroughPreservesHTMLCharacters(t *testing.T) {
	var out, stderr bytes.Buffer
	if err := dispatch(context.Background(), identityTool(`{"value":"a<b>c&d"}`), nil, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Value != "a<b>c&d" {
		t.Fatalf("decoded string changed: %q", payload.Value)
	}
	if !strings.Contains(out.String(), `"value":"a<b>c&d"`) {
		t.Fatalf("string bytes escaped: %s", &out)
	}
	if strings.Count(out.String(), "\n") != 1 {
		t.Fatalf("framing changed: %q", out.String())
	}
	assertOutputIdentity(t, out.Bytes())
}

func TestPluginJSONStampPreservesPayloadBytes(t *testing.T) {
	const meta = `"_meta":{"serving_plugin":{"id":"owner","origin":"project","version":"2.3"}}`
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"unsorted keys", `{"z":1,"id":"x","a":[1,2]}`, `{"z":1,"id":"x","a":[1,2],` + meta + `}`},
		{"pretty framing", " \t{\n  \"z\": 1,\n  \"id\": \"x\"\n}\r\n ", " \t{\n  \"z\": 1,\n  \"id\": \"x\"," + meta + "\n}\r\n "},
		{"empty", `{}`, `{` + meta + `}`},
		{"empty pretty", "{\n \t}\n", "{" + meta + "\n \t}\n"},
		{"value bytes", `{"z":9007199254740993123456789,"id":"a<b>c&d","a":1.2300e+42,"escaped":"\u003c"}`, `{"z":9007199254740993123456789,"id":"a<b>c&d","a":1.2300e+42,"escaped":"\u003c",` + meta + `}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := stampPluginJSON([]byte(tc.raw), identityTool(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tc.want {
				t.Fatalf("payload bytes or metadata position changed\n got: %q\nwant: %q", got, tc.want)
			}
			if !json.Valid(got) {
				t.Fatalf("invalid stamped JSON: %q", got)
			}
			assertOutputIdentity(t, got)
		})
	}
}

func TestPluginJSONStampIdentityPreservesHTMLCharacters(t *testing.T) {
	bt := identityTool(`{}`)
	bt.ServingIdentity.ID = "owner<>&"
	got, err := stampPluginJSON([]byte(`{}`), bt)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"_meta":{"serving_plugin":{"id":"owner<>&","origin":"project","version":"2.3"}}}`; string(got) != want {
		t.Fatalf("identity bytes escaped: %s", got)
	}
}

func TestReadJSONControlOutput(t *testing.T) {
	for _, tt := range []struct {
		name, stdout string
		exit         int
		valid        bool
	}{
		{"object", " { \"n\":9007199254740993 }\n", 0, true},
		{"array", " [1,2]\n", 0, true},
		{"scalar", "true\n", 0, true},
		{"prose", "note\n", 0, false},
		{"trailing junk", "{} tail\n", 0, false},
		{"jsonl failure", "{}\n{}\n", 7, false},
		{"missing stdout", "", 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			raw, err := json.Marshal(coreplugin.CLIControlEnvelope{CLI: &coreplugin.CLIControl{
				Stdout: tt.stdout, Stderr: "provider diagnostic\n", ExitCode: tt.exit,
			}})
			if err != nil {
				t.Fatal(err)
			}
			bt := identityTool(string(raw))
			bt.Schema = listSchema()
			out, stderr, err := runListFormatFixture(t, bt, "list", "--output-format", "json")
			if tt.valid {
				if err != nil || !json.Valid([]byte(out)) || stderr != "provider diagnostic\n" {
					t.Fatalf("expected one JSON value with separate diagnostics, stdout=%q stderr=%q err=%v", out, stderr, err)
				}
				if tt.name == "object" {
					assertOutputIdentity(t, []byte(out))
					if !strings.Contains(out, `"n":9007199254740993`) {
						t.Fatalf("object number was changed: %s", out)
					}
				} else if out != tt.stdout {
					t.Fatalf("payload was changed: %q", out)
				}
				return
			}
			if err == nil || out != "" || !strings.Contains(stderr, "INVALID_PLUGIN_OUTPUT") ||
				!strings.Contains(stderr, "provider diagnostic") {
				t.Fatalf("expected routed output error, stdout=%q stderr=%q err=%v", out, stderr, err)
			}
			if tt.exit != 0 && err.(interface{ ExitCode() int }).ExitCode() != tt.exit {
				t.Fatalf("provider exit changed: %v", err)
			}
		})
	}
}
