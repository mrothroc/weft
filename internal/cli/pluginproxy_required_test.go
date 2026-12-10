package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/plugincheck"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/quest"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

type requiredInputWire struct {
	plugin.Transport
	requests []*plugin.Request
}

func (w *requiredInputWire) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	w.requests = append(w.requests, req)
	return &plugin.Response{Result: json.RawMessage(`{"ok":true}`)}, nil
}

const requiredInputToolPrefix = "required_input_fixture_"

func runRequiredInputCLI(t *testing.T, tool app.ActiveBundleTool, args ...string) (string, string, []*plugin.Request, error) {
	t.Helper()
	wire := &requiredInputWire{}
	tool.Transport = wire
	// The registry attaches host commands by tool name. Keep this fixture
	// from moving those commands onto its temporary root.
	tool.Name = requiredInputToolPrefix + tool.Name
	cmd := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	if err := pluginproxy.Register(cmd, []app.ActiveBundleTool{tool}); err != nil {
		t.Fatal(err)
	}
	defer pluginproxy.Reset(cmd)
	var out, stderr bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&stderr)
	cmd.SetArgs(append([]string{tool.Name}, args...))
	err := cmd.Execute()
	return out.String(), stderr.String(), wire.requests, err
}

func TestRequiredInputFixtureKeepsHostCommands(t *testing.T) {
	dispatchParent, watchParent := tasksDispatchCmd.Parent(), tasksWatchCmd.Parent()
	tool := requiredTool(t, "tasks", `{"properties":{"action":{"const":"probe"}}}`)
	_, stderr, sent, err := runRequiredInputCLI(t, tool, "probe")
	if err != nil || len(sent) != 1 {
		t.Fatalf("fixture execution: err=%v sends=%d stderr=%q", err, len(sent), stderr)
	}
	if tasksDispatchCmd.Parent() != dispatchParent || tasksWatchCmd.Parent() != watchParent {
		t.Fatal("fixture changed host task subcommand parentage")
	}
}

func requiredTool(t *testing.T, name, schema string) app.ActiveBundleTool {
	t.Helper()
	var raw map[string]any
	if err := json.Unmarshal([]byte(schema), &raw); err != nil {
		t.Fatal(err)
	}
	return app.ActiveBundleTool{Name: name, OwnerPlugin: "fixture", Schema: mcp.FlattenPluginSchema(raw), ActionSchemas: mcp.ActionSchemasByName(raw)}
}

func TestGeneratedRequiredInputs(t *testing.T) {
	t.Setenv(plugincheck.DisableDiagnostics, "")
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(cliartifact.RepositoryPath(filepath.Join("plugins", "weft-local", path)))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	manifest, err := plugin.ParseManifest(read("plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	dp := plugin.DiscoveredPlugin{Manifest: manifest, Source: plugin.SourceEmbedded, ReadFile: func(path string) ([]byte, error) { return read(path), nil }}
	tools := bootstrapToolsForDiscoveredPlugin(dp)
	tools = append(tools, requiredTool(t, "quest", string(quest.SchemaJSON)))
	if len(tools) != len(manifest.Bundle.Tools)+1 {
		t.Fatalf("got %d generated tools for %d bundle declarations plus quest", len(tools), len(manifest.Bundle.Tools))
	}
	paths, omissions := 0, 0
	for _, tool := range tools {
		data := quest.SchemaJSON
		if tool.Name != "quest" {
			index := slices.IndexFunc(manifest.Bundle.Tools, func(decl plugin.BundleTool) bool { return decl.Name == tool.Name })
			if index < 0 {
				t.Fatalf("unexpected generated tool %s", tool.Name)
			}
			decl := manifest.Bundle.Tools[index]
			if decl.Schema != nil {
				data, err = json.Marshal(decl.Schema)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				data = read(decl.SchemaPath)
			}
		}
		var raw requiredCorpusSchema
		if err := json.Unmarshal(data, &raw); err != nil {
			t.Fatal(err)
		}
		actions := raw.OneOf
		if len(actions) == 0 {
			actions = []requiredCorpusSchema{{}}
		}
		for _, branch := range actions {
			paths++
			action := branch.Properties["action"].Const
			prefix := []string{}
			if action != "" {
				prefix = append(prefix, action)
			}
			flags := make(map[string]string)
			fields := append(slices.Clone(raw.Required), branch.Required...)
			slices.Sort(fields)
			for _, name := range slices.Compact(fields) {
				if name == "action" {
					continue
				}
				def, ok := branch.Properties[name]
				if !ok {
					def, ok = raw.Properties[name]
				}
				if !ok {
					t.Fatalf("%s %s has no declaration for %s", tool.Name, action, name)
				}
				flags[name] = def.flagValue(t)
			}
			omissions += len(flags)
			t.Run(strings.TrimSpace(tool.Name+" "+action), func(t *testing.T) {
				checkRequiredInputRow(t, tool, prefix, flags)
			})
		}
	}
	if paths < 86 || omissions < 77 {
		t.Fatalf("incomplete sweep: %d paths, %d omissions", paths, omissions)
	}
	t.Logf("checked %d tools, %d paths and %d omissions", len(tools), paths, omissions)
}

type requiredCorpusSchema struct {
	OneOf      []requiredCorpusSchema            `json:"oneOf"`
	Required   []string                          `json:"required"`
	Properties map[string]requiredCorpusProperty `json:"properties"`
}

type requiredCorpusProperty struct {
	Type  requiredCorpusType `json:"type"`
	Const string             `json:"const"`
	Enum  []string           `json:"enum"`
}

// requiredCorpusType accepts a JSON Schema type written as one name or as a
// list of names, such as the [array, string] union a decision field declares.
type requiredCorpusType []string

func (t *requiredCorpusType) UnmarshalJSON(data []byte) error {
	var one string
	if err := json.Unmarshal(data, &one); err == nil {
		*t = requiredCorpusType{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*t = many
	return nil
}

// flagType is the type the CLI binds for the property's named flag. A union
// that includes string binds a textual flag; other shapes go through --json.
func (t requiredCorpusType) flagType() string {
	if len(t) == 1 || !slices.Contains(t, "string") {
		if len(t) == 0 {
			return ""
		}
		return t[0]
	}
	return "string"
}

func (p requiredCorpusProperty) flagValue(t *testing.T) string {
	t.Helper()
	if p.Const != "" {
		return p.Const
	}
	if len(p.Enum) > 0 {
		return p.Enum[0]
	}
	switch p.Type.flagType() {
	case "string":
		return "fixture"
	case "integer", "number":
		return "0"
	case "boolean":
		return "false"
	case "object":
		return "{}"
	case "array":
		return "[]"
	default:
		t.Fatalf("unsupported required input type %q", []string(p.Type))
		return ""
	}
}

func checkRequiredInputRow(t *testing.T, tool app.ActiveBundleTool, prefix []string, flags map[string]string) {
	t.Helper()
	names := make([]string, 0, len(flags))
	for name := range flags {
		names = append(names, name)
	}
	slices.Sort(names)
	argsWithout := func(omit string) []string {
		args := slices.Clone(prefix)
		for _, name := range names {
			if name != omit {
				args = append(args, "--"+strings.ReplaceAll(name, "_", "-")+"="+flags[name])
			}
		}
		return args
	}
	out, _, _, helpErr := runRequiredInputCLI(t, tool, append(slices.Clone(prefix), "--help")...)
	if helpErr != nil {
		t.Fatal(helpErr)
	}
	for _, name := range names {
		flag := "--" + strings.ReplaceAll(name, "_", "-")
		if !requiredUsageLine(out, flag) {
			t.Errorf("help did not mark %s required", flag)
		}
		t.Run("omit_"+name, func(t *testing.T) {
			stdout, stderr, sent, err := runRequiredInputCLI(t, tool, argsWithout(name)...)
			var diagnostic bytes.Buffer
			scans := 0
			emitPluginFailureDiagnosticsWith(&diagnostic, err, false, func(string) pluginCheckReport {
				scans++
				return pluginCheckReport{}
			})
			want := flag
			if len(prefix) == 0 {
				want = strings.TrimPrefix(flag, "--")
			}
			if err == nil || !strings.Contains(err.Error(), want) || (len(prefix) > 0 && !strings.Contains(stderr, "INVALID_PARAMS")) || stdout != "" || len(sent) != 0 || scans != 0 || diagnostic.Len() != 0 || strings.Contains(stderr, "plugin build-version check") {
				t.Fatalf("omission %s: err=%v sends=%d inspections=%d stdout=%q stderr=%q diagnostic=%q", flag, err, len(sent), scans, stdout, stderr, diagnostic.String())
			}
		})
	}
	_, stderr, sent, err := runRequiredInputCLI(t, tool, argsWithout("")...)
	if err != nil || len(sent) != 1 {
		t.Fatalf("valid input: sends=%d err=%v stderr=%q", len(sent), err, stderr)
	}
	var envelope struct {
		Tool      string                     `json:"tool"`
		Arguments map[string]json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(sent[0].Params, &envelope); err != nil || envelope.Tool != requiredInputToolPrefix+tool.Name {
		t.Fatalf("unexpected tool request %s: %v", sent[0].Params, err)
	}
	if len(prefix) != 0 && string(envelope.Arguments["action"]) != `"`+prefix[0]+`"` {
		t.Errorf("unexpected action in %s", sent[0].Params)
	}
	for _, key := range names {
		if _, present := envelope.Arguments[key]; !present {
			t.Errorf("valid request lacks %s: %s", key, sent[0].Params)
		}
	}
}

func requiredUsageLine(out, flag string) bool {
	for line := range strings.SplitSeq(out, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), flag+" ") && strings.Contains(line, "(required") {
			return true
		}
	}
	return false
}

func TestRequiredInputAlternativesNameSources(t *testing.T) {
	tool := requiredTool(t, "choice_probe", `{
		"type":"object", "properties":{"action":{"const":"choose"}},
		"allOf":[{"properties":{"shared":{"type":"boolean"}},"required":["shared"]}],
		"oneOf":[{"properties":{"action":{"const":"choose"},"left":{"type":"string"},"right":{"type":"string"},"solo":{"type":"string"},"extra":{"type":"object"}},
			"oneOf":[{"required":["left","right"]},{"required":["solo"]}]}]}`)
	for _, tt := range []struct {
		name string
		args []string
		want []string
	}{
		{"flag_conflict", []string{"--left=L", "--right=R", "--solo=S"}, []string{"conflicting", "flag --left", "flag --right", "flag --solo"}},
		{"mixed_conflict", []string{"--left=L", "--right=R", `--json={"solo":"S"}`}, []string{"conflicting", "flag --left", "flag --right", "JSON parameter", "solo"}},
		{"json_conflict", []string{`--json={"left":"L","right":"R","solo":"S"}`}, []string{"conflicting", "JSON parameter", "left", "right", "solo"}},
		{"missing", []string{"--left=L"}, []string{"exactly one", "--right", "--solo"}},
		{"valid_group", []string{"--left=L", "--right=R"}, nil},
		{"valid_json", []string{`--json={"solo":"S"}`}, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, stderr, sent, err := runRequiredInputCLI(t, tool, append([]string{"choose", "--shared=false"}, tt.args...)...)
			if tt.want == nil {
				if err != nil || len(sent) != 1 {
					t.Fatalf("valid input: sends=%d err=%v stderr=%q", len(sent), err, stderr)
				}
				return
			}
			if err == nil || len(sent) != 0 || !strings.Contains(stderr, "INVALID_PARAMS") {
				t.Fatalf("expected local refusal: sends=%d err=%v stderr=%q", len(sent), err, stderr)
			}
			for _, part := range tt.want {
				if !strings.Contains(stderr, part) {
					t.Errorf("missing %q in %q", part, stderr)
				}
			}
			if tt.name == "json_conflict" && strings.Contains(stderr, "flag --") {
				t.Errorf("JSON supplied input described as flags: %s", stderr)
			}
		})
	}
}

func TestTaskRequiredIDAliases(t *testing.T) {
	path := cliartifact.RepositoryPath("plugins/weft-local/schemas/tasks.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tool := requiredTool(t, "tasks", string(raw))
	for _, action := range []string{"get", "update", "delete"} {
		t.Run(action, func(t *testing.T) {
			for _, id := range []string{"--task-id=fixture", "--id=fixture", "fixture"} {
				_, stderr, sent, err := runRequiredInputCLI(t, tool, action, id)
				if err != nil || len(sent) != 1 || !strings.Contains(string(sent[0].Params), `"task_id":"fixture"`) {
					t.Fatalf("%s: sends=%d err=%v stderr=%q", id, len(sent), err, stderr)
				}
			}
		})
	}
	for _, key := range []string{"id", "task_id"} {
		t.Run("json_"+key, func(t *testing.T) {
			_, stderr, sent, err := runRequiredInputCLI(t, tool, "update", `--json={"`+key+`":"fixture","update_fields":{"name":"new"}}`)
			if err != nil || len(sent) != 1 {
				t.Fatalf("JSON: sends=%d err=%v stderr=%q", len(sent), err, stderr)
			}
			wire := string(sent[0].Params)
			if !strings.Contains(wire, `"`+key+`":"fixture"`) || !strings.Contains(wire, `"update_fields":{"name":"new"}`) {
				t.Fatalf("JSON payload changed: %s", wire)
			}
			if key == "id" && strings.Contains(wire, `"task_id"`) {
				t.Fatalf("legacy input rewritten: %s", wire)
			}
		})
	}
}

func TestRequiredInputsShapeRefresh(t *testing.T) {
	old := requiredTool(t, "refresh_probe", `{"properties":{"action":{"const":"run"},"item":{"type":"string"}}}`)
	next := requiredTool(t, "refresh_probe", `{"properties":{"action":{"const":"run"},"item":{"type":"string"}},"required":["item"]}`)
	t.Run("before_parse", func(t *testing.T) {
		root := &cobra.Command{Use: "weft", SilenceErrors: true}
		defer pluginproxy.Reset(root)
		wire := &requiredInputWire{}
		next.Transport = wire
		for _, tool := range []app.ActiveBundleTool{old, next} {
			if err := pluginproxy.Register(root, []app.ActiveBundleTool{tool}); err != nil {
				t.Fatal(err)
			}
		}
		var stdout, stderr bytes.Buffer
		root.SetOut(&stdout)
		root.SetErr(&stderr)
		root.SetArgs([]string{old.Name, "run", "--help"})
		if err := root.Execute(); err != nil || !requiredUsageLine(stdout.String(), "--item") {
			t.Fatalf("changed shape help: err=%v stdout=%q", err, stdout.String())
		}
		root.SetArgs([]string{old.Name, "run"})
		command, _, err := root.Find([]string{old.Name, "run"})
		if err != nil {
			t.Fatal(err)
		}
		if err := command.Flags().Set("help", "false"); err != nil {
			t.Fatal(err)
		}
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "--item") || len(wire.requests) != 0 {
			t.Fatalf("changed shape omitted input: err=%v sends=%d", err, len(wire.requests))
		}
	})
	t.Run("after_parse", func(t *testing.T) {
		root := &cobra.Command{Use: "weft", SilenceErrors: true}
		defer pluginproxy.Reset(root)
		wire := &requiredInputWire{}
		next.Transport = wire
		if err := pluginproxy.Register(root, []app.ActiveBundleTool{old}); err != nil {
			t.Fatal(err)
		}
		root.PersistentPreRunE = func(*cobra.Command, []string) error {
			return pluginproxy.Register(root, []app.ActiveBundleTool{next})
		}
		command, _, err := root.Find([]string{old.Name, "run"})
		if err != nil {
			t.Fatal(err)
		}
		var stderr bytes.Buffer
		command.SetErr(&stderr)
		root.SetArgs([]string{old.Name, "run", "--item=sentinel"})
		if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "command inputs changed") || len(wire.requests) != 0 {
			t.Fatalf("stale parsed command: err=%v sends=%d", err, len(wire.requests))
		}
	})
}
