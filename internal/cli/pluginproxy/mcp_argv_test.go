package pluginproxy

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/app"
)

func TestMCPSyntaxRejectedAndCLIStillDispatches(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		args     []string
		wantExit int
		acted    bool
	}{
		{"CLI", []string{"tasks", "create", "--project-id", "X", "--name", "Y"}, 0, true},
		{"MCP", []string{"tasks", "action=create", "project_id=X", "name=Y"}, 1, false},
	} {
		cmd := exec.Command(binary, append([]string{"-test.run=^TestMCPArgvChild$", "--"}, tc.args...)...)
		cmd.Env = append(os.Environ(), "WEFT_ARGV_TEST_CHILD=1")
		out, err := cmd.CombinedOutput()
		code := 0
		if err != nil {
			exit, ok := err.(*exec.ExitError)
			if !ok {
				t.Fatal(err)
			}
			code = exit.ExitCode()
		}
		t.Logf("weft %s: exit=%d output=%s", strings.Join(tc.args, " "), code, out)
		if code != tc.wantExit || !strings.Contains(string(out), fmt.Sprintf("acted=%v", tc.acted)) {
			t.Errorf("%s: exit=%d want=%d; output=%s", tc.name, code, tc.wantExit, out)
		}
		if tc.name == "MCP" && (!strings.Contains(string(out), "MCP syntax") || !strings.Contains(string(out), "weft tasks create --project-id")) {
			t.Errorf("missing CLI equivalent: %s", out)
		}
	}
}

func TestMCPArgvChild(t *testing.T) {
	if os.Getenv("WEFT_ARGV_TEST_CHILD") != "1" {
		return
	}
	transport := &fakeTransport{}
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"action":     map[string]any{"type": "string", "enum": []any{"create"}},
		"project_id": map[string]any{"type": "string"},
		"name":       map[string]any{"type": "string"},
	}}
	bt := testTool(schema, transport)
	bt.Name = "tasks"
	root := &cobra.Command{Use: "weft", SilenceErrors: true, SilenceUsage: true}
	if err := Register(root, []app.ActiveBundleTool{bt}); err != nil {
		t.Fatal(err)
	}

	args := os.Args
	for len(args) > 0 && args[0] != "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		t.Fatal("missing child argv")
	}
	out, _, err := executeCommand(t, root, args[1:]...)
	fmt.Printf("acted=%v\n%s", transport.lastReq != nil, out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}
