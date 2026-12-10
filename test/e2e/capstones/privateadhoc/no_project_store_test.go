//go:build darwin || linux

package privateadhoc

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func noProjectStore(t *testing.T, binary string) {
	const code = "NO_PROJECT_STORE"
	const guidance = "weft init"
	const project = "outside-project-fixture"
	cli := newUnmarkedFixture(t, binary)
	result := cli.run(t, "projects", "create", "--name", project)
	var exit *exec.ExitError
	if !errors.As(result.err, &exit) || exit.ExitCode() != 1 {
		t.Errorf("project creation CLI should exit 1: %s", result.diagnostic())
	}
	stderr := "\n" + result.stderr.String()
	const errorPrefix = "\nError: "
	var diagnostic string
	if start := strings.LastIndex(stderr, errorPrefix); start >= 0 {
		diagnostic = stderr[start+len(errorPrefix):]
	}
	if !strings.HasPrefix(diagnostic, code+":") {
		t.Errorf("project creation CLI should report %s in its error: %q", code, diagnostic)
	}
	if _, advice, _ := strings.Cut(diagnostic, "\nTry: "); !strings.Contains(advice, guidance) {
		t.Errorf("project creation CLI should advise %q: %q", guidance, diagnostic)
	}
	cli.checkNoProjectFiles(t, "CLI")

	// Fresh state lets each frontend expose a store creation independently.
	mcp := newUnmarkedFixture(t, binary)
	t.Cleanup(func() { mcp.checkNoProjectFiles(t, "MCP after exit") })
	session := e2eutil.StartMCPOutsideProject(t, mcp.binary, mcp.root, mcp.env)
	response := session.TryCallTool("projects", map[string]any{"action": "create", "name": project})
	mcp.checkNoProjectFiles(t, "MCP after tools/call")
	if err := session.CloseAndReap(5 * time.Second); err != nil {
		t.Errorf("close MCP session: %v", err)
	}
	if response.Error != nil {
		t.Fatalf("expected a projects tool result, got JSON-RPC error: %s", response.Error)
	}
	tool := e2eutil.ParseToolResult(t, response.Result)
	if !tool.IsError {
		t.Errorf("expected a project creation tool refusal: %s", response.Result)
	}
	// The refusal is the first item; MCP responses also append a daemon_freshness item.
	if len(tool.Content) == 0 || tool.Content[0].Type != "text" {
		t.Fatalf("expected the refusal as the first text item from projects: %s", response.Result)
	}
	var refusal struct {
		Code    string
		Details struct {
			NextAction string `json:"next_action"`
		}
	}
	if err := json.Unmarshal([]byte(tool.Content[0].Text), &refusal); err != nil {
		t.Fatalf("decode projects tool refusal: %v (%s)", err, tool.Content[0].Text)
	}
	if refusal.Code != code {
		t.Errorf("projects tool refusal code = %q, want %q", refusal.Code, code)
	}
	if !strings.Contains(refusal.Details.NextAction, guidance) {
		t.Errorf("projects tool should advise %q: %q", guidance, refusal.Details.NextAction)
	}
}

func newUnmarkedFixture(t *testing.T, binary string) *fixture {
	t.Helper()
	f := newCommandFixture(t, binary)
	f.root = filepath.Join(f.home, "working")
	state := filepath.Join(f.home, storepaths.DirName)
	for _, path := range []string{f.root, state} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write(t, filepath.Join(state, "config.json"), "{}", 0600)
	assertAbsent(t, filepath.Join(state, storepaths.ProjectMarkerFileName))
	return f
}

func (f *fixture) checkNoProjectFiles(t *testing.T, surface string) {
	t.Helper()
	state := filepath.Join(f.home, storepaths.DirName)
	db := filepath.Join(state, storepaths.ProjectDBFileName)
	for _, path := range []string{
		db, db + "-wal", db + "-shm",
		filepath.Join(state, storepaths.ProjectMarkerFileName), filepath.Join(f.root, storepaths.DirName),
	} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) { // #nosec G703 -- probes fixture paths beneath the test's temporary directories.
			t.Errorf("%s: expected %s to be absent: %v", surface, path, err)
		}
	}
}
