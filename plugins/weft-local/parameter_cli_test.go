package weftlocal

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
	"wefthq.dev/weft/internal/cli/pluginproxy"
	"wefthq.dev/weft/internal/mcp"
)

// A cached pre-suppression CLI schema can still send retired flags. Exercise the
// actual Cobra -> transport -> typed-handler boundary in a separate process,
// proving the rejection propagates as a nonzero process exit, not a JSON success.
//
// The stale flag is synthesized in TestParameterRuntimeCLIProcess rather than
// read from schemas/full/code.json: that file is now the post-retirement source
// of truth and, by design, no longer advertises an unconsumed code parameter.
// Retiring the last one is what made the flag stale, so the fixture reconstructs
// the shape an older CLI was built from.
func TestParameterRuntimeCLI(t *testing.T) {
	for _, mode := range []string{"refuse", "consume"} {
		t.Run(mode, func(t *testing.T) {
			executable, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(executable, "-test.run=^TestParameterRuntimeCLIProcess$")
			cmd.Env = append(os.Environ(), "WEFT_PARAMETER_PROOF="+mode)
			output, err := cmd.CombinedOutput()
			if mode == "refuse" {
				if err == nil || !strings.Contains(string(output), `parameter "project_id"`) {
					t.Fatalf("expected nonzero named refusal; error=%v output=%s", err, output)
				}
			} else if err != nil || !strings.Contains(string(output), "proof-session") {
				t.Fatalf("positive control failed: %v %s", err, output)
			}
			t.Logf("%s: %s", mode, output)
		})
	}
}

func TestParameterRuntimeCLIProcess(t *testing.T) {
	mode := os.Getenv("WEFT_PARAMETER_PROOF")
	if mode == "" {
		t.Skip("subprocess helper")
	}
	p := &Plugin{handlers: map[string]HandlerFunc{}}
	registerAllHandlers(p)
	raw, err := os.ReadFile("schemas/full/code.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err = json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	// Re-declare the retired root parameter so the CLI under test is built the
	// way a cached pre-retirement CLI was. Root properties are merged into every
	// action view by mcp.ActionSchemasByName, so this restores `--project-id` on
	// `code status`; the live plugin must still refuse it BY NAME. Asserting the
	// paramcontract refusal (not cobra's "unknown flag") is the point of this
	// arm, and it is only reachable when the flag is declared.
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatal("schemas/full/code.json has no root properties object")
	}
	props["project_id"] = map[string]any{"type": "string"}
	root := &cobra.Command{Use: "weft", SilenceUsage: true, SilenceErrors: true}
	root.SetOut(os.Stdout)
	root.SetErr(os.Stderr)
	if err = pluginproxy.Register(root, []app.ActiveBundleTool{{Name: "code", OwnerPlugin: "weft-local", Component: "tools", Schema: mcp.FlattenPluginSchema(schema), ActionSchemas: mcp.ActionSchemasByName(schema), Transport: renameTransport{p: p, t: t}}}); err != nil {
		t.Fatal(err)
	}
	args := []string{"code", "status", "--session-id", "proof-session", "--cursor", "0"}
	if mode == "refuse" {
		args = append(args, "--project-id", "discarded")
	}
	root.SetArgs(args)
	if err = root.ExecuteContext(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
