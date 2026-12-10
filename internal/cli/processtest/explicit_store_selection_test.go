package processtest

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// TestExplicitStoreSelectionCLI builds the real entrypoint and checks the
// operator's stdout, stderr and exit code. The alternate provider uses the real
// local binary with a storage-only manifest omitting consumes_local_store: no
// cloud code, credentials, network service, mock transport or live writes.
func TestExplicitStoreSelectionCLI(t *testing.T) {
	cliartifact.ParallelProcess(t)
	repo, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "weft")
	build := cliartifact.OwnedGoCommand(t, nil, "build", "-o", binary, "./cmd/weft")
	build.Dir = repo
	if out, err := cliartifact.RunSharedCompile(t.Context(), build); err != nil {
		t.Fatalf("build real CLI: %v\n%s", err, out)
	}
	localBinary := filepath.Join(repo, "internal/plugin/bundled/staged/weft-local/bin/weft-local")
	if _, err := os.Stat(localBinary); err != nil {
		t.Fatalf("run make build before this suite: %v", err)
	}

	fixture := func(t *testing.T, remote bool) string {
		t.Helper()
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, ".weft"), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ".weft", "project-root"), nil, 0600); err != nil {
			t.Fatal(err)
		}
		if remote {
			if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte("{}"), 0600); err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, ".weft", "plugins", "isolated-remote")
			if err := os.MkdirAll(dir, 0755); err != nil {
				t.Fatal(err)
			}
			manifest := fmt.Sprintf("name: isolated-remote\nversion: 0.1.0\ntransport: stdio\nbinary: %q\ncomponents:\n  storage:\n    enabled: true\n", localBinary)
			if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	run := func(t *testing.T, root, envDB, route string, args ...string) (string, string, int) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		exe := binary
		if route == "init-only" {
			exe, err = cliartifact.CLIExecutable()
			if err != nil {
				t.Fatal(err)
			}
			args = append([]string{"-test.run=^TestStorageReadCLIChild$", "--"}, args...)
		}
		cmd := exec.CommandContext(ctx, exe, args...)
		cmd.Dir = root
		for _, entry := range os.Environ() {
			if !strings.HasPrefix(entry, "WEFT_") && !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "XDG_") {
				cmd.Env = append(cmd.Env, entry)
			}
		}
		cmd.Env = append(cmd.Env, "HOME="+root, "WEFT_API_URL=", "WEFT_DB="+envDB, "WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(root, "cache"))
		if route == "init-only" {
			cmd.Env = append(cmd.Env, "WEFT_STORAGE_TEST_CHILD=init-only")
		}
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		code := 0
		if err != nil {
			if cmd.ProcessState == nil {
				t.Fatal(err)
			}
			code = cmd.ProcessState.ExitCode()
		}
		t.Logf("weft %s [WEFT_DB=%q] => exit=%d stdout=%q stderr=%q", strings.Join(args, " "), envDB, code, stdout.String(), stderr.String())
		return stdout.String(), stderr.String(), code
	}

	for _, route := range []string{"binary", "init-only"} {
		for _, selection := range []string{"flag-before", "flag-after", "flag-equals", "env", "env-and-flag", "empty-flag"} {
			t.Run("refuse/"+route+"/"+selection, func(t *testing.T) {
				root := fixture(t, true)
				db := filepath.Join(root, "selected", "sandbox.db")
				if err := os.Mkdir(filepath.Dir(db), 0755); err != nil {
					t.Fatal(err)
				}
				args := []string{"projects", "list"}
				envDB := ""
				switch selection {
				case "flag-before":
					args = append([]string{"--db", db}, args...)
				case "flag-after":
					args = append(args, "--db", db)
				case "flag-equals":
					args = append(args, "--db="+db)
				case "empty-flag":
					args = append(args, "--db=")
				case "env":
					envDB = db
				case "env-and-flag":
					envDB = db
					args = append(args, "--db", filepath.Join(root, "ignored.db"))
				}
				out, stderr, code := run(t, root, envDB, route, args...)
				if code != 1 || out != "" || !strings.Contains(stderr, "--db/WEFT_DB") || !strings.Contains(stderr, "isolated-remote") || !strings.Contains(stderr, "provider configuration and credentials") {
					t.Fatalf("--db/WEFT_DB with active provider isolated-remote must refuse: exit=%d stdout=%q stderr=%q", code, out, stderr)
				}
				for _, path := range []string{db, filepath.Join(root, ".weft", "sdlc.db")} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("refusal reached storage at %s: %v", path, err)
					}
				}
			})
		}
	}
	t.Run("remote-default", func(t *testing.T) {
		root := fixture(t, true)
		_, stderr, code := run(t, root, "", "binary", "projects", "list")
		if code != 0 {
			t.Fatalf("default must not refuse remote provider: %s", stderr)
		}
		assertAbsentCLIStore(t, filepath.Join(root, ".weft", "sdlc.db"))
	})
	for _, selection := range []string{"flag", "env", "env-over-flag"} {
		t.Run("local-positive/"+selection, func(t *testing.T) {
			root := fixture(t, false)
			db := filepath.Join(root, "selected", "sandbox.db")
			if err := os.Mkdir(filepath.Dir(db), 0755); err != nil {
				t.Fatal(err)
			}
			envDB := ""
			prefix := []string{"--db", db}
			if selection != "flag" {
				envDB = db
				prefix = nil
			}
			ignored := filepath.Join(root, "ignored.db")
			if selection == "env-over-flag" {
				prefix = []string{"--db", ignored}
			}
			args := append(append([]string{}, prefix...), "projects", "create", "--name", "selected-local-store")
			out, stderr, code := run(t, root, envDB, "binary", args...)
			if code != 0 || !strings.Contains(out, "selected-local-store") {
				t.Fatalf("local create: %d %s %s", code, out, stderr)
			}
			out, stderr, code = run(t, root, envDB, "binary", append(prefix, "projects", "list")...)
			if code != 0 || !strings.Contains(out, "selected-local-store") {
				t.Fatalf("local persisted read: %d %s %s", code, out, stderr)
			}
			if _, err := os.Stat(db); err != nil {
				t.Fatal(err)
			}
			for _, path := range []string{ignored, filepath.Join(root, ".weft", "sdlc.db")} {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("wrong store selected at %s: %v", path, err)
				}
			}
		})
	}
	for _, remote := range []bool{false, true} {
		for _, selection := range []string{"flag", "env"} {
			t.Run(fmt.Sprintf("quest-sibling/remote=%t/%s", remote, selection), func(t *testing.T) {
				root := fixture(t, remote)
				db := filepath.Join(root, "selected", "sandbox.db")
				if err := os.Mkdir(filepath.Dir(db), 0755); err != nil {
					t.Fatal(err)
				}
				envDB := ""
				args := []string{"--db", db, "quest", "new", "--title", "isolated-core-quest"}
				if selection == "env" {
					envDB = db
					args = args[2:]
				}
				out, stderr, code := run(t, root, envDB, "binary", args...)
				if code != 0 {
					t.Fatalf("core-only selection: %d %s %s", code, out, stderr)
				}
				questDB := filepath.Join(filepath.Dir(db), "quest.db")
				if _, err := os.Stat(questDB); err != nil {
					t.Fatalf("quest sibling %s: %v", questDB, err)
				}
				for _, path := range []string{db, filepath.Join(root, ".weft", "quest.db")} {
					if _, err := os.Stat(path); !os.IsNotExist(err) {
						t.Fatalf("unexpected core/provider store %s: %v", path, err)
					}
				}
				t.Logf("remote=%t %s: quest.db created beside selected path; provider store untouched", remote, selection)
			})
		}
	}
}
