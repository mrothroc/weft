//go:build darwin || linux

package runcomposition_test

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func TestJournalCLIChild(t *testing.T) {
	if len(os.Args) < 4 || os.Args[2] != "--" || os.Args[3] != "journal-cli" {
		return
	}
	os.Args = append([]string{"weft"}, os.Args[4:]...)
	cli.Execute()
	os.Exit(0)
}

func TestSandboxedEngineCanRunReadCommands(t *testing.T) {
	f := newCodexCacheFixture(t, executionTwoStates, "workspace-write", false)
	home := t.TempDir()
	t.Setenv("HOME", home)
	checkSandboxedReads(t, f, home)
}

func TestSandboxedEngineGrantsJournalUnderDefaultRuntime(t *testing.T) {
	f := newCodexCacheFixture(t, executionTwoStates, "workspace-write", false)
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("WEFT_RUNTIME_DIR", "")
	f.deps.Adhoc.RuntimeInputs = runtimepath.Capture()
	layout, err := runtimepath.Resolve("", home)
	if err != nil {
		t.Fatal(err)
	}
	f.runtime = layout.Root
	checkSandboxedReads(t, f, home)
}

func checkSandboxedReads(t *testing.T, f codexCacheFixture, home string) {
	t.Helper()
	if _, err := f.dispatch(t); err != nil {
		t.Fatal(err)
	}
	runtimeRoot, root := f.runtime, f.root
	for n := 1; n <= 2; n++ {
		t.Run([]string{"fresh", "resume"}[n-1], func(t *testing.T) {
			args := f.argv(t, "codex", n)
			var cfg struct {
				Sandbox struct {
					Roots []string `toml:"writable_roots"`
					Slash bool     `toml:"exclude_slash_tmp"`
					Temp  bool     `toml:"exclude_tmpdir_env_var"`
				} `toml:"sandbox_workspace_write"`
				Shell struct {
					Set map[string]string `toml:"set"`
				} `toml:"shell_environment_policy"`
			}
			var settings []string
			for i, arg := range args {
				if i > 0 && args[i-1] == "-c" {
					settings = append(settings, arg)
				}
			}
			if err := toml.Unmarshal([]byte(strings.Join(settings, "\n")), &cfg); err != nil {
				t.Fatal(err)
			}
			journal := filepath.Join(runtimeRoot, "maintenance")
			if !cfg.Sandbox.Slash || !cfg.Sandbox.Temp || !slices.Contains(cfg.Sandbox.Roots, journal) || cfg.Shell.Set["WEFT_RUNTIME_DIR"] != runtimeRoot {
				t.Fatalf("unsafe sandbox: %v", settings)
			}
			info, err := os.Lstat(journal)
			if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
				t.Fatalf("journal %v: %v", info, err)
			}
			workers := filepath.Join(runtimeRoot, "workers")
			if err := os.MkdirAll(workers, 0700); err != nil {
				t.Fatal(err)
			}
			// Replay the captured policy with the seeded checkout as the sandbox workspace.
			// A separate fixture process executes the real CLI driver under that policy.
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			seed := func(argv ...string) string {
				cmd := exec.CommandContext(t.Context(), binary, append([]string{"-test.run=^TestJournalCLIChild$", "--", "journal-cli"}, argv...)...)
				cmd.Dir = root
				cmd.Stderr = os.Stderr
				out, err := cmd.Output()
				var obj struct {
					ID string `json:"id"`
				}
				if err != nil || json.Unmarshal(out, &obj) != nil || obj.ID == "" {
					t.Fatalf("seed: %v %s", err, out)
				}
				return obj.ID
			}
			project := seed("projects", "create", "--name", filepath.Base(t.TempDir()))
			task := seed("tasks", "create", "--project-id", project, "--name", "bounded work", "--description", "fixture")
			auth := filepath.Join(home, ".weft", "auth.json")
			if err := os.MkdirAll(filepath.Dir(auth), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(auth, []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			tmp := f.cacheRecord(t, n).tmp
			if cfg.Shell.Set["TMPDIR"] != tmp || cfg.Shell.Set["GOTMPDIR"] != tmp || !slices.Contains(cfg.Sandbox.Roots, tmp) {
				t.Fatal("scratch settings differ from the engine environment")
			}
			// The dispatcher has already retired scratch after confirmed drain.
			if err := os.MkdirAll(tmp, 0700); err != nil {
				t.Fatal(err)
			}
			script := `#!/bin/sh
set -eu
echo scratch > "$TMPDIR/probe"
if (echo leak >> "$HOME/.weft/auth.json") 2>/dev/null; then exit 41; fi
if (echo leak > "$WEFT_RUNTIME_DIR/workers/probe") 2>/dev/null; then exit 42; fi
exec "$1" '-test.run=^TestJournalCLIChild$' -- journal-cli tasks get "$2"
`
			fake := filepath.Join(t.TempDir(), "reader")
			executortest.WriteFakeEngine(t, fake, script)
			cmdArgs := []string{fake, binary, task}
			roots := append(cfg.Sandbox.Roots, root)
			for _, path := range roots {
				for _, protected := range []string{workers, auth, filepath.Join(home, ".weft", "adhoc-authorities")} {
					if rel, err := filepath.Rel(path, protected); err != nil || (rel != ".." && !strings.HasPrefix(rel, "../")) {
						t.Fatalf("%q exposed by %q", protected, path)
					}
				}
			}
			if confined, ok := confineJournalReader(t, roots, cmdArgs); ok {
				cmdArgs = confined
			} else {
				t.Log("kernel sandbox unavailable, exercising portable policy and mode-bit control")
				if os.Geteuid() == 0 {
					t.Skip("root bypasses mode-bit control")
				}
				if err := os.Chmod(workers, 0500); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(auth, 0400); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					if err := os.Chmod(workers, 0700); err != nil {
						t.Error(err)
					}
					if err := os.Chmod(auth, 0600); err != nil {
						t.Error(err)
					}
				})
			}
			cmd := exec.CommandContext(t.Context(), cmdArgs[0], cmdArgs[1:]...)
			cmd.Dir = root
			index := filepath.Join(journal, "index.json")
			// Pin the old inode so multiple replacements cannot recycle it.
			old, err := os.Open(index)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := old.Close(); err != nil {
					t.Error(err)
				}
			}()
			before, err := old.Stat()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Env = os.Environ()
			for key, value := range cfg.Shell.Set {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
			out, err := cmd.CombinedOutput()
			if err != nil || !strings.Contains(string(out), "bounded work") || !strings.Contains(string(out), task) {
				t.Fatalf("nested read: %v %s", err, out)
			}
			after, err := os.Stat(index)
			if err != nil || os.SameFile(before, after) {
				t.Fatalf("expected nested enrollment in %q: %v", index, err)
			}
		})
	}
}
