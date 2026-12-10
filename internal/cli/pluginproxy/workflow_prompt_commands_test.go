// Guard the `weft ...` command lines embedded in the stock workflow prompts.
//
// A workflow state's prompt_template / retry_prompt tells an agent which weft
// command to run next. Those prompts are prose in YAML, so nothing type-checks
// them: a flag can be renamed on the CLI and the prompt keeps naming the old
// one. That already shipped — the design state's prompt told the engine to run
// `weft designs review --task ... --project-name ...`, while the real command
// accepts `--task-id` and has no `--project-name` at all. The engine's next
// action was a usage error, visible only when a design reached review.
//
// The fix is this guard: every `weft <tool> <action> --flag ...` line found in
// sdlc-contract/workflows/*.yaml is resolved against the cobra command tree
// that internal/cli/pluginproxy builds from the bundled weft-local plugin's
// tool schemas (plus the host's static root commands). An unknown command or
// an unknown flag on a resolved command fails, naming the file, line, command
// and offending token.
//
// SCOPE, STATED HONESTLY: the command tree here is built from the schemas
// shipped IN THIS REPO's bundled weft-local plugin. It proves the prompts
// match the CLI weft ships; it cannot see an out-of-repo plugin's tool set or
// an external plugin's extra commands. A prompt that names a command provided
// only by an installed third-party plugin would be reported as unknown here —
// which is the honest reading: this repo cannot promise a surface it does not
// carry. Likewise this checks only that a flag is DECLARED on the resolved
// command, not that the line is a complete, executable invocation.
package pluginproxy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/mcp"
)

// TestWorkflowPromptCommandsResolveAgainstCLI builds the proxy command tree
// from the bundled weft-local schemas and checks every `weft ...` line in the
// workflow YAML prompts against it.
func TestWorkflowPromptCommandsResolveAgainstCLI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := workflowPromptCommandTree(t)

	workflowDir := filepath.Join(repoRootForPluginproxyTest(), "sdlc-contract", "workflows")
	entries, err := os.ReadDir(workflowDir)
	if err != nil {
		t.Fatalf("read workflow dir %s: %v", workflowDir, err)
	}

	found := 0
	var problems []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".yaml") {
			continue
		}
		path := filepath.Join(workflowDir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		for _, command := range workflowPromptLines(string(data)) {
			lineNo, line := command.number, command.text
			found++
			_, err := checkWorkflowPromptLine(root, line)
			if err != nil {
				problems = append(problems, fmt.Sprintf("%s:%d: %s", filepath.Join("sdlc-contract", "workflows", name), lineNo, err))
			}
		}
	}

	if len(problems) > 0 {
		t.Fatalf("workflow prompts name commands or flags the CLI does not declare (%d):\n  %s\n\n"+
			"Fix the prompt to match the command the bundled plugin actually exposes, or declare the flag in the tool schema.",
			len(problems), strings.Join(problems, "\n  "))
	}
	t.Logf("checked %d `weft ...` prompt line(s) against the bundled plugin command tree", found)
}

// An empty shipped command corpus is valid: artifact stages must not run the
// storage CLI. Explicit fixtures below keep extraction and validation exercised.
type workflowPromptLine struct {
	number int
	text   string
}

func workflowPromptLines(data string) []workflowPromptLine {
	var result []workflowPromptLine
	for i, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "weft ") {
			result = append(result, workflowPromptLine{i + 1, line})
		}
	}
	return result
}

func TestWorkflowPromptCommandScannerFixtures(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := workflowPromptCommandTree(t)
	for _, tc := range []struct {
		line  string
		valid bool
	}{
		{"weft designs create --task-id {task_id} --problem-analysis '<problem>'", true},
		{"weft designs review --task-id {task_id}", true},
		{"weft designs review --task {task_id} --project-name project", false},
		{"weft missing-command --task-id task", false},
		{"weft designs review --task-id 'unterminated", false},
	} {
		t.Run(tc.line, func(t *testing.T) {
			lines := workflowPromptLines("prompt_template: |\n  " + tc.line + "\n  plain prose\n")
			if len(lines) != 1 || lines[0].number != 2 || lines[0].text != tc.line {
				t.Fatalf("scanner lost fixture: %+v", lines)
			}
			path, err := checkWorkflowPromptLine(root, lines[0].text)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v path=%v error=%v", tc.valid, path, err)
			}
			if tc.valid && strings.Join(path, " ") != "designs "+strings.Fields(tc.line)[2] {
				t.Fatalf("wrong command: %v", path)
			}
		})
	}
	if len(workflowPromptLines("prompt_template: |\n  Write declared artifacts.\n")) != 0 {
		t.Fatal("prose became a CLI command")
	}
}

// workflowPromptCommandTree builds the root cobra command with the bundled
// weft-local action subcommands registered, exactly as production does: the
// manifest names each tool and its schema file, and the proxy turns the
// action-scoped schema into flags. Host static root commands (version, mcp)
// are added as inert placeholders so a prompt naming one resolves.
func workflowPromptCommandTree(t *testing.T) *cobra.Command {
	t.Helper()

	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	for _, name := range []string{"version", "mcp"} {
		root.AddCommand(&cobra.Command{Use: name, RunE: func(*cobra.Command, []string) error { return nil }})
	}

	manifest := loadWeftLocalManifest(t)
	if manifest.Bundle == nil || len(manifest.Bundle.Tools) == 0 {
		t.Fatal("bundled weft-local manifest declares no bundle tools")
	}
	var tools []app.ActiveBundleTool
	for _, bt := range manifest.Bundle.Tools {
		if bt.SchemaPath == "" {
			continue
		}
		rawSchema := loadWeftLocalToolSchema(t, bt.Name)
		tools = append(tools, app.ActiveBundleTool{
			Name:          bt.Name,
			Description:   bt.Description,
			Schema:        mcp.FlattenPluginSchema(rawSchema),
			ActionSchemas: mcp.ActionSchemasByName(rawSchema),
			Component:     "tools",
			OwnerPlugin:   manifest.Name,
			PositionalID:  bt.PositionalID,
		})
	}
	if err := Register(root, tools); err != nil {
		t.Fatalf("Register bundled tools: %v", err)
	}
	return root
}

// checkWorkflowPromptLine tokenizes one prompt line and resolves its command
// path and flags. It returns the resolved command path (for the positive
// controls) and an error naming every unknown flag, or the first unknown
// command, on the line.
func checkWorkflowPromptLine(root *cobra.Command, line string) ([]string, error) {
	tokens, err := tokenizeWeftLine(line)
	if err != nil {
		return nil, err
	}
	if len(tokens) < 2 || tokens[0] != "weft" {
		return nil, fmt.Errorf("line does not start with a weft command: %q", line)
	}

	// Resolve the command path: consume subcommand names until the first
	// flag/argument-shaped token. A `{placeholder}` position is data, not a
	// command name.
	cmd := root
	path := []string{}
	for _, token := range tokens[1:] {
		if strings.HasPrefix(token, "-") || strings.HasPrefix(token, "{") {
			break
		}
		child := childByName(cmd, token)
		if child == nil {
			// Not a subcommand of what we have resolved so far. When at
			// least one level resolved, this is a positional argument
			// (e.g. `weft designs get <id>`) and we stop resolving; at the
			// root there is no such escape hatch, so it is an unknown
			// command.
			if cmd != root {
				break
			}
			return nil, fmt.Errorf("unknown command %q in `%s` (no such subcommand of %q)", token, line, strings.Join(append([]string{"weft"}, path...), " "))
		}
		cmd = child
		path = append(path, token)
	}
	if cmd == root {
		return nil, fmt.Errorf("no command resolved in %q", line)
	}

	// Walk the flags. Value-bearing flags consume their next token; short
	// boolean flags do not. `--flag=value` and `-f` forms are handled. Every
	// unknown flag on the line is collected so one run reports them all.
	var unknown []string
	for i := 2; i < len(tokens); i++ {
		token := tokens[i]
		if token == "--" {
			break
		}
		if strings.HasPrefix(token, "-") && token != "-" {
			name := strings.TrimLeft(token, "-")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
			}
			// pflag's Lookup takes the bare name; the CLI renders it with
			// a leading `--` and kebab-cases the schema's snake_case keys.
			flagName := strings.ReplaceAll(name, "_", "-")
			if cmd.Flags().Lookup(flagName) == nil {
				unknown = append(unknown, token)
				continue
			}
			if eq := strings.IndexByte(token, '='); eq < 0 {
				if f := cmd.Flags().Lookup(flagName); f != nil && !flagIsBoolean(f) {
					i++ // consume the flag's value token
				}
			}
		}
	}
	if len(unknown) > 0 {
		return path, fmt.Errorf("unknown flag(s) %s on `%s` (not declared by the bundled plugin schema)",
			strings.Join(unknown, ", "), strings.Join(append([]string{"weft"}, path...), " "))
	}

	return path, nil
}

// tokenizeWeftLine splits a prompt line on whitespace while keeping a
// single-quoted argument (the design prompt's `--content '<...>'`) as one
// token. Quotes are stripped; a bare `{placeholder}` token survives as the
// literal placeholder text, which is fine because the resolver treats a
// `{`-prefixed token as data.
func tokenizeWeftLine(line string) ([]string, error) {
	var tokens []string
	var current strings.Builder
	inSingle, inDouble := false, false
	started := false

	flush := func() {
		if started {
			tokens = append(tokens, current.String())
			current.Reset()
			started = false
		}
	}

	for _, r := range line {
		switch {
		case r == '\'' && !inDouble:
			inSingle = !inSingle
			started = true
		case r == '"' && !inSingle:
			inDouble = !inDouble
			started = true
		case (r == ' ' || r == '\t') && !inSingle && !inDouble:
			flush()
		default:
			current.WriteRune(r)
			started = true
		}
	}
	if inSingle || inDouble {
		return nil, fmt.Errorf("unterminated quote in %q", line)
	}
	flush()
	return tokens, nil
}

func flagIsBoolean(f *pflag.Flag) bool {
	return f != nil && (f.Value.Type() == "bool" || f.NoOptDefVal != "")
}
