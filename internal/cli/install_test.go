package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// withInstallTestEnv routes installOutput into a buffer, sandboxes HOME so
// adapter Detect calls write under the temp dir, and stubs exec.LookPath
// to never find any client binary (so --all detection is driven only by
// config-file presence in the sandbox). It returns the captured buffer,
// the sandbox dir (== fake $HOME), and a cleanup func.
func withInstallTestEnv(t *testing.T) (*bytes.Buffer, string, func()) {
	t.Helper()
	dir := t.TempDir()

	// Resolve the Go cache locations from the REAL environment before HOME
	// moves, because GOPATH defaults to $HOME/go and GOCACHE to the user cache
	// dir — both of which follow HOME once it is reassigned.
	gopath := os.Getenv("GOPATH")
	if gopath == "" {
		gopath = filepath.Join(os.Getenv("HOME"), "go")
	}
	gomodcache := os.Getenv("GOMODCACHE")
	if gomodcache == "" {
		gomodcache = filepath.Join(gopath, "pkg", "mod")
	}
	gocache := os.Getenv("GOCACHE")
	if gocache == "" {
		userCache, err := os.UserCacheDir()
		if err != nil {
			t.Fatalf("resolve user cache dir: %v", err)
		}
		gocache = filepath.Join(userCache, "go-build")
	}

	// t.Setenv restores every variable when the test ends, whether or not the
	// caller invokes the returned cleanup. That matters: os.Setenv is
	// PROCESS-GLOBAL and Go runs one test binary per package, so a caller that
	// discards cleanup leaves HOME pointing at this sandbox for every later
	// test in the binary. Several tests in this package shell out to `go
	// build`; with GOPATH defaulting to $HOME/go, one of them would then
	// recreate this directory — already removed by t.TempDir's cleanup — and
	// download a ~435 MB module cache into it that nothing will ever delete.
	t.Setenv("HOME", dir)

	// Pin the caches explicitly so a `go` subprocess cannot write into the
	// sandbox even if something else moves HOME. Pointing at the developer's
	// real shared cache also avoids re-downloading the module graph per run.
	t.Setenv("GOPATH", gopath)
	t.Setenv("GOMODCACHE", gomodcache)
	t.Setenv("GOCACHE", gocache)

	prevOutput := installOutput
	buf := &bytes.Buffer{}
	installOutput = buf
	prevLook := installLookPath
	installLookPath = func(string) (string, error) {
		return "", exec.ErrNotFound
	}
	// HOME and the Go cache vars are restored by t.Setenv at test end; cleanup
	// only has to undo the package-level hooks.
	cleanup := func() {
		installOutput = prevOutput
		installLookPath = prevLook
	}
	return buf, dir, cleanup
}

// resetInstallFlags resets the install/uninstall flag values to their
// declared defaults. Cobra holds flag values on the command struct across
// executeFixtureRoot(t) calls, so without this any prior --all=true would leak
// into the next test case.
func resetInstallFlags(t *testing.T) {
	t.Helper()
	for _, c := range []*cobra.Command{installCmd, uninstallCmd} {
		c.Flags().VisitAll(func(f *pflag.Flag) {
			if err := f.Value.Set(f.DefValue); err != nil {
				t.Fatalf("reset flag %s on %s: %v", f.Name, c.Name(), err)
			}
			f.Changed = false
		})
	}
}

// executeFixtureRoot uses the same invocation binding as Execute, after the
// test has selected its HOME, cwd and command arguments. Restore callbacks and
// cohort contexts before another fixture invokes the shared Cobra tree.
func executeFixtureRoot(t *testing.T) error {
	t.Helper()
	restore := newInvocation().bind(rootCmd)
	defer restore()
	restoreContexts := preserveCommandContexts(rootCmd)
	defer restoreContexts()
	return rootCmd.Execute()
}

// execCmd runs rootCmd with the given args after resetting sticky flag
// state. Used by tests that already set up withInstallTestEnv themselves.
func execCmd(t *testing.T, args ...string) error {
	t.Helper()
	resetInstallFlags(t)
	rootCmd.SetArgs(args)
	return executeFixtureRoot(t)
}

// runCmd is the simplest harness: sandboxes the env, runs the command, and
// returns the captured stdout buffer. Use this for negative tests that
// don't need to inspect the filesystem.
func runCmd(t *testing.T, args ...string) (*bytes.Buffer, error) {
	t.Helper()
	buf, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)
	err := execCmd(t, args...)
	return buf, err
}

func TestInstallRequiresClientOrAll(t *testing.T) {
	if _, err := runCmd(t, "install"); err == nil {
		t.Errorf("expected error when neither --client nor --all is given")
	}
}

func TestInstallRejectsUnknownClient(t *testing.T) {
	if _, err := runCmd(t, "install", "--client", "nope"); err == nil {
		t.Errorf("expected error for unknown client")
	}
}

func TestInstallRejectsBothClientAndAll(t *testing.T) {
	if _, err := runCmd(t, "install", "--client", "cursor", "--all"); err == nil {
		t.Errorf("expected error when both --client and --all set")
	}
}

func TestInstallRejectsBadScope(t *testing.T) {
	if _, err := runCmd(t, "install", "--client", "cursor", "--scope", "bogus"); err == nil {
		t.Errorf("expected error for invalid scope")
	}
}

// TestInstallClaudeCodeUserDryRun verifies that --dry-run prints the
// would-be config and DOES NOT write the file.
func TestInstallClaudeCodeUserDryRun(t *testing.T) {
	buf, dir, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)
	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "user", "--dry-run"); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected ~/.claude.json to be absent after dry-run, got err=%v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "would install weft") {
		t.Errorf("expected dry-run banner, got:\n%s", out)
	}
	if !strings.Contains(out, "[dry-run]") {
		t.Errorf("expected [dry-run] tag, got:\n%s", out)
	}
	if !strings.Contains(out, `"mcpServers"`) {
		t.Errorf("expected rendered JSON to contain mcpServers, got:\n%s", out)
	}
	if !strings.Contains(out, `"weft"`) {
		t.Errorf("expected rendered JSON to mention weft, got:\n%s", out)
	}
	if !strings.Contains(out, `"type": "stdio"`) {
		t.Errorf("expected stdio type for claude-code, got:\n%s", out)
	}
}

// TestInstallCursorUserWrites verifies a real write to a sandboxed HOME and
// that the resulting file has the right shape.
func TestInstallCursorUserWrites(t *testing.T) {
	_, dir, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)
	if err := execCmd(t, "install", "--client", "cursor", "--scope", "user", "--install-db", "/custom/weft.db"); err != nil {
		t.Fatalf("execute: %v", err)
	}
	path := filepath.Join(dir, ".cursor", "mcp.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read written file: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse: %v", err)
	}
	servers := doc["mcpServers"].(map[string]any)
	weft := servers["weft"].(map[string]any)
	if weft["command"] == "" {
		t.Errorf("missing command: %v", weft)
	}
	if _, ok := weft["type"]; ok {
		t.Errorf("cursor entry must not have type field, got %v", weft["type"])
	}
	if _, ok := weft["env"]; ok {
		t.Errorf("unexpected server environment: %v", weft["env"])
	}
	if want := []any{"--db", "/custom/weft.db", "mcp"}; !reflect.DeepEqual(weft["args"], want) {
		t.Errorf("server args = %v, want %v", weft["args"], want)
	}
}

// TestInstallIdempotent ensures running install twice produces a single
// entry with the latest values.
func TestInstallIdempotent(t *testing.T) {
	_, dir, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	if err := execCmd(t, "install", "--client", "cursor", "--scope", "user", "--install-db", "/v1.db"); err != nil {
		t.Fatalf("first execute: %v", err)
	}
	if err := execCmd(t, "install", "--client", "cursor", "--scope", "user", "--install-db", "/v2.db"); err != nil {
		t.Fatalf("second execute: %v", err)
	}

	path := filepath.Join(dir, ".cursor", "mcp.json")
	data, _ := os.ReadFile(path)
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse: %v", err)
	}
	servers := doc["mcpServers"].(map[string]any)
	if len(servers) != 1 {
		t.Errorf("expected exactly 1 server entry, got %d: %v", len(servers), servers)
	}
	weft := servers["weft"].(map[string]any)
	if _, exists := weft["env"]; exists {
		t.Errorf("expected env to be omitted after re-install, got %v", weft["env"])
	}
	wantArgs := []any{"--db", "/v2.db", "mcp"}
	if !reflect.DeepEqual(weft["args"], wantArgs) {
		t.Errorf("expected args %v after re-install, got %v", wantArgs, weft["args"])
	}
	t.Logf("reinstalled one entry with args %v and no env", weft["args"])
}

// TestUninstallPreservesOthers ensures uninstall removes only the weft
// entry, leaving sibling entries intact.
func TestUninstallPreservesOthers(t *testing.T) {
	_, dir, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	cursorDir := filepath.Join(dir, ".cursor")
	if err := os.MkdirAll(cursorDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	seed := map[string]any{
		"mcpServers": map[string]any{
			"sibling": map[string]any{
				"command": "/bin/sibling",
			},
		},
	}
	data, _ := json.MarshalIndent(seed, "", "  ")
	path := filepath.Join(cursorDir, "mcp.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("seed: %v", err)
	}

	if err := execCmd(t, "install", "--client", "cursor", "--scope", "user"); err != nil {
		t.Fatalf("install execute: %v", err)
	}
	if err := execCmd(t, "uninstall", "--client", "cursor", "--scope", "user"); err != nil {
		t.Fatalf("uninstall execute: %v", err)
	}

	data, _ = os.ReadFile(path)
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parse: %v", err)
	}
	servers := doc["mcpServers"].(map[string]any)
	if _, ok := servers["weft"]; ok {
		t.Errorf("weft entry should have been removed: %v", servers)
	}
	if _, ok := servers["sibling"]; !ok {
		t.Errorf("sibling entry should have been preserved: %v", servers)
	}
}

// TestInstallProjectScope ensures --scope project picks the right path
// for clients that support it (claude-code, cursor).
func TestInstallProjectScope(t *testing.T) {
	tmp := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmp, ".git"), 0o755); err != nil {
		t.Fatalf("mkdir .git: %v", err)
	}
	prevWd, _ := os.Getwd()
	if err := os.Chdir(tmp); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	_, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	if err := execCmd(t, "install", "--client", "claude-code", "--scope", "project"); err != nil {
		t.Fatalf("execute: %v", err)
	}

	root, _ := os.Getwd()
	projectFile := filepath.Join(root, ".mcp.json")
	if _, err := os.Stat(projectFile); err != nil {
		t.Errorf("expected project .mcp.json at %s: %v", projectFile, err)
	}
}

// TestInstallProjectScopeCodexSkipped ensures codex is gracefully skipped
// (with a message) rather than failing the whole command when the user
// asks for project scope but codex doesn't support one.
func TestInstallProjectScopeCodexSkipped(t *testing.T) {
	tmp := t.TempDir()
	_ = os.MkdirAll(filepath.Join(tmp, ".git"), 0o755)
	prevWd, _ := os.Getwd()
	_ = os.Chdir(tmp)
	t.Cleanup(func() { _ = os.Chdir(prevWd) })

	buf, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	err := execCmd(t, "install", "--client", "codex", "--scope", "project")
	if err != nil {
		t.Errorf("expected codex+project to be skipped, got error: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "skipped codex") {
		t.Errorf("expected skipped-codex message, got:\n%s", out)
	}
}

// TestInstallAllNoneDetected exercises --all when neither config files nor
// binaries are present. We expect a clean error.
func TestInstallAllNoneDetected(t *testing.T) {
	buf, _, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)
	err := execCmd(t, "install", "--all", "--scope", "user")
	if err == nil {
		t.Errorf("expected error when no clients detected, got buf=%q", buf.String())
	}
}

// TestInstallAllDetectsConfigPresence seeds a cursor config and runs --all;
// only cursor should be touched.
func TestInstallAllDetectsConfigPresence(t *testing.T) {
	buf, dir, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	cursorDir := filepath.Join(dir, ".cursor")
	_ = os.MkdirAll(cursorDir, 0o755)
	_ = os.WriteFile(filepath.Join(cursorDir, "mcp.json"), []byte("{}"), 0o600)

	if err := execCmd(t, "install", "--all", "--scope", "user"); err != nil {
		t.Fatalf("execute: %v", err)
	}
	out := buf.String()
	if !strings.Contains(out, "installed weft") {
		t.Errorf("expected install confirmation, got:\n%s", out)
	}
	if !strings.Contains(out, ".cursor") {
		t.Errorf("expected cursor in output, got:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(dir, ".claude.json")); err == nil {
		t.Errorf("claude-code was written despite no detection signal")
	}
	if _, err := os.Stat(filepath.Join(dir, ".codex", "config.toml")); err == nil {
		t.Errorf("codex was written despite no detection signal")
	}
}

// TestUninstallDryRunPrintsDiffWithoutWriting verifies the uninstall
// dry-run does not modify the file.
func TestUninstallDryRunPrintsDiffWithoutWriting(t *testing.T) {
	_, dir, cleanup := withInstallTestEnv(t)
	t.Cleanup(cleanup)

	if err := execCmd(t, "install", "--client", "cursor", "--scope", "user"); err != nil {
		t.Fatalf("install: %v", err)
	}
	path := filepath.Join(dir, ".cursor", "mcp.json")
	before, _ := os.ReadFile(path)

	if err := execCmd(t, "uninstall", "--client", "cursor", "--scope", "user", "--dry-run"); err != nil {
		t.Fatalf("uninstall dry-run: %v", err)
	}

	after, _ := os.ReadFile(path)
	if !bytes.Equal(before, after) {
		t.Errorf("dry-run modified the file:\nbefore: %s\nafter:  %s", before, after)
	}
}

func TestInstallEntryUsesProjectSelection(t *testing.T) {
	for name, client := range map[string]string{"typed-json": "claude-code", "toml": "codex", "plain-json": "cursor"} {
		t.Run(name, func(t *testing.T) {
			buf, _, cleanup := withInstallTestEnv(t)
			t.Cleanup(cleanup)
			if err := execCmd(t, "install", "--client", client, "--scope", "user", "--dry-run"); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(buf.String(), "WEFT_DB") {
				t.Fatalf("generated entry carries WEFT_DB:\n%s", buf)
			}
			t.Log("generated entry has no database environment override")
		})
	}
}

func TestInstallUpgradesDatabaseEnvironment(t *testing.T) {
	for _, legacy := range []bool{true, false} {
		name := "explicit"
		if legacy {
			name = "old-default"
		}
		t.Run(name, func(t *testing.T) {
			buf, home, cleanup := withInstallTestEnv(t)
			t.Cleanup(cleanup)
			if err := os.MkdirAll(filepath.Join(home, ".cursor"), 0700); err != nil {
				t.Fatal(err)
			}
			db := filepath.Join(home, "explicit.db")
			if legacy {
				db = filepath.Join(home, ".weft", "sdlc.db")
			}
			path := filepath.Join(home, ".cursor", "mcp.json")
			input := map[string]any{"mcpServers": map[string]any{
				"weft": map[string]any{
					"command": "weft", "args": []string{"mcp"},
					"env": map[string]string{"WEFT_DB": db, "FIXTURE_SETTING": "keep"},
				},
				"other": map[string]any{"command": "other"},
			}}
			raw, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			if err := execCmd(t, "install", "--client", "cursor"); err != nil {
				t.Fatal(err)
			}
			raw, err = os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var cfg struct {
				Servers map[string]struct {
					Command string
					Args    []string
					Env     map[string]string
				} `json:"mcpServers"`
			}
			if err := json.Unmarshal(raw, &cfg); err != nil {
				t.Fatal(err)
			}
			wantArgs := []string{"--db", db, "mcp"}
			if legacy {
				wantArgs = []string{"mcp"}
			}
			entry := cfg.Servers["weft"]
			if !reflect.DeepEqual(entry.Args, wantArgs) || !reflect.DeepEqual(entry.Env, map[string]string{"FIXTURE_SETTING": "keep"}) || cfg.Servers["other"].Command != "other" {
				t.Fatalf("unexpected upgrade: %s", raw)
			}
			if strings.Contains(buf.String(), "former HOME default") != legacy {
				t.Fatalf("upgrade guidance mismatch: %s", buf)
			}
		})
	}
}
