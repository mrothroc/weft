//go:build unix

package cli

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// readOnlyChildMarker separates the child test's own flags from the command
// arguments under test.
const readOnlyChildMarker = "readonly-child"

// mcpDocsOnlyProbe is a complete MCP client exchange: initialize, the
// initialized notification, then a docs list tool call. The child's stdin
// closes after it, so the docs-only server observes EOF and exits.
const mcpDocsOnlyProbe = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2024-11-05","capabilities":{},"clientInfo":{"name":"readonly-probe","version":"0"}}}
{"jsonrpc":"2.0","method":"notifications/initialized"}
{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"docs","arguments":{"action":"list"}}}
`

// TestReadOnlyNoStateChildProcess is the in-process entry the no-state and
// denial tests exec. It rewrites os.Args to the requested command and calls the
// production Execute path, so every command runs exactly as an operator would.
func TestReadOnlyNoStateChildProcess(t *testing.T) {
	if os.Getenv("GO_READONLY_CHILD") != "1" {
		return
	}
	for i, arg := range os.Args {
		if arg != readOnlyChildMarker {
			continue
		}
		os.Args = append([]string{os.Args[0]}, os.Args[i+1:]...)
		Execute()
		return
	}
	t.Fatal("missing child arguments")
}

type readOnlyRoots struct {
	home, weftHome, runtime, authority string
}

func newReadOnlyRoots(t *testing.T) readOnlyRoots {
	t.Helper()
	base := m0PhysicalDir(t)
	roots := readOnlyRoots{
		home:      filepath.Join(base, "home"),
		weftHome:  filepath.Join(base, "weft-home"),
		runtime:   filepath.Join(base, "runtime"),
		authority: filepath.Join(base, "authority"),
	}
	for _, dir := range []string{roots.home, roots.weftHome, roots.runtime, roots.authority} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return roots
}

// readOnlyChildEnv builds the child environment with four fresh private roots.
// runtimeenv.MarkerEnv tells the child's TestMain it already owns isolation, so
// these exact roots are the ones observed after the run.
func readOnlyChildEnv(t *testing.T, roots readOnlyRoots) []string {
	t.Helper()
	overrides := map[string]string{
		"HOME":                      roots.home,
		"USERPROFILE":               roots.home,
		"WEFT_HOME":                 roots.weftHome,
		"WEFT_DB":                   "",
		"WEFT_API_TOKEN":            "",
		"WEFT_AUTH_TOKEN":           "",
		"WEFT_AUTH_TOKEN_PATH":      "",
		"WEFT_TENANT_ID":            "",
		"WEFT_WORKER_CREDENTIAL":    "",
		"WEFT_BUNDLED_PLUGIN_CACHE": "",
		"GO_READONLY_CHILD":         "1",
		runtimeenv.MarkerEnv:        "1",
		runtimepath.Env:             roots.runtime,
		runtimepath.AuthorityEnv:    roots.authority,
	}
	var environment []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		if _, replaced := overrides[key]; !replaced {
			environment = append(environment, entry)
		}
	}
	for key, value := range overrides {
		environment = append(environment, key+"="+value)
	}
	return environment
}

func runReadOnlyChild(t *testing.T, roots readOnlyRoots, cwd, stdin string, args ...string) (string, error) {
	t.Helper()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	childArgs := []string{"-test.run=^TestReadOnlyNoStateChildProcess$", "--", readOnlyChildMarker}
	childArgs = append(childArgs, args...)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, executable, childArgs...)
	cmd.Dir = cwd
	cmd.Env = readOnlyChildEnv(t, roots)
	cmd.Stdin = strings.NewReader(stdin)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err = cmd.Run()
	return out.String(), err
}

func assertReadOnlyRootsEmpty(t *testing.T, label string, roots readOnlyRoots) {
	t.Helper()
	for _, dir := range []string{roots.home, roots.weftHome, roots.runtime, roots.authority} {
		var found []string
		_ = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || path == dir {
				return nil
			}
			found = append(found, path)
			return nil
		})
		if len(found) != 0 {
			t.Fatalf("%s: state appeared under %s:\n  %s", label, dir, strings.Join(found, "\n  "))
		}
	}
}

func readOnlyChildCwd(t *testing.T) string {
	t.Helper()
	cwd := m0PhysicalDir(t)
	m0MarkOwnProject(t, cwd)
	return cwd
}

// TestReadOnlyCommandsCreateNoState is the guard the allowlist comment names:
// every allowlisted entry point must leave fresh HOME, WEFT_HOME,
// WEFT_RUNTIME_DIR and WEFT_ADHOC_AUTHORITY_ROOT untouched.
func TestReadOnlyCommandsCreateNoState(t *testing.T) {
	for _, entry := range readOnlyEnrollmentCommands {
		t.Run(strings.Join(entry.Args, "_"), func(t *testing.T) {
			roots := newReadOnlyRoots(t)
			stdin := ""
			if entry.DocsOnly {
				stdin = mcpDocsOnlyProbe
			}
			output, err := runReadOnlyChild(t, roots, readOnlyChildCwd(t), stdin, entry.Args...)
			if err != nil {
				t.Fatalf("read-only command %v failed: %v\n%s", entry.Args, err, output)
			}
			assertReadOnlyRootsEmpty(t, strings.Join(entry.Args, " "), roots)
		})
	}
}

// TestReadOnlyAllowlistControlEnrolls is the same-harness control: a command
// outside the allowlist still creates the maintenance journal.
func TestReadOnlyAllowlistControlEnrolls(t *testing.T) {
	roots := newReadOnlyRoots(t)
	output, _ := runReadOnlyChild(t, roots, readOnlyChildCwd(t), "", "plugin", "list")
	lock := filepath.Join(roots.runtime, "maintenance", "enrollment.lock")
	if _, err := os.Stat(lock); err != nil {
		t.Fatalf("control command did not create %s: %v\n%s", lock, err, output)
	}
}

// TestMaintenanceJournalDeniedReadOnlyCommandsStillRun is the AC1 evidence: with
// the journal's enrollment.lock pre-created 0400 inside a 0500 maintenance
// directory, allowlisted read-only commands still work while a state-creating
// command refuses rather than proceeding.
func TestMaintenanceJournalDeniedReadOnlyCommandsStillRun(t *testing.T) {
	roots := newReadOnlyRoots(t)
	cwd := readOnlyChildCwd(t)
	journal := filepath.Join(roots.runtime, "maintenance")
	if err := os.MkdirAll(journal, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(journal, "enrollment.lock"), nil, 0400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(journal, 0500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(journal, 0700)
		_ = os.RemoveAll(journal)
	})

	if output, err := runReadOnlyChild(t, roots, cwd, "", "docs", "list"); err != nil {
		t.Fatalf("docs list failed with a denied journal: %v\n%s", err, output)
	}

	output, err := runReadOnlyChild(t, roots, cwd, mcpDocsOnlyProbe, "mcp", "--docs-only")
	if err != nil {
		t.Fatalf("mcp --docs-only failed with a denied journal: %v\n%s", err, output)
	}
	if !strings.Contains(output, `"protocolVersion"`) || !strings.Contains(output, `"id":1`) {
		t.Fatalf("mcp --docs-only did not answer initialize:\n%s", output)
	}

	output, err = runReadOnlyChild(t, roots, cwd, "", "plugin", "list")
	if err == nil {
		t.Fatalf("state-creating command proceeded without enrolling:\n%s", output)
	}
	if !strings.Contains(output, "enrollment.lock") && !strings.Contains(output, "permission denied") && !strings.Contains(output, "maintenance coordination refused") {
		t.Fatalf("state-creating command did not report an enrollment error:\n%s", output)
	}
}
