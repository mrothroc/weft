package processtest

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// storeCommandErr performs storeCommand's setup but returns setup errors instead
// of failing the test, so callers running off the test goroutine can collect them
// and report on the test goroutine. Nothing here calls a t method that can fail
// the test; t.Cleanup and t.Context are goroutine-safe.
func storeCommandErr(t *testing.T, cwd, home string, args ...string) (*exec.Cmd, error) {
	t.Helper()
	binary, err := cliartifact.CLIExecutable()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(t.Context()), 30*time.Second)
	t.Cleanup(cancel)
	// os.MkdirTemp, not t.TempDir: t.TempDir fails the test itself on error, which
	// is runtime.Goexit when the caller is a worker goroutine.
	runtimeDir, err := os.MkdirTemp("", "weft-store-runtime-")
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = os.RemoveAll(runtimeDir) })
	if err := os.Chmod(runtimeDir, 0700); err != nil {
		return nil, err
	}
	child := exec.CommandContext(ctx, binary, append([]string{"-test.run=^TestStorageReadCLIChild$", "--"}, args...)...)
	child.Dir = cwd
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "WEFT_") && !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "USERPROFILE=") {
			child.Env = append(child.Env, entry)
		}
	}
	child.Env = append(child.Env, "HOME="+home, "USERPROFILE="+home, "WEFT_HOME="+filepath.Join(home, ".weft"),
		"WEFT_RUNTIME_DIR="+runtimeDir, "WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(home, "bundle"),
		"WEFT_STORAGE_TEST_CHILD=execute", "WEFT_API_URL=")
	return child, nil
}

func storeCommand(t *testing.T, cwd, home string, args ...string) *exec.Cmd {
	t.Helper()
	child, err := storeCommandErr(t, cwd, home, args...)
	if err != nil {
		t.Fatal(err)
	}
	return child
}

func runStoreCommand(t *testing.T, cwd, home string, args ...string) (int, string) {
	t.Helper()
	return runStoreChild(t, storeCommand(t, cwd, home, args...))
}

func runStoreChild(t *testing.T, cmd *exec.Cmd) (int, string) {
	t.Helper()
	out, err := cmd.CombinedOutput()
	if err != nil && cmd.ProcessState == nil {
		t.Fatal(err)
	}
	return cmd.ProcessState.ExitCode(), string(out)
}

func assertMarkerFreeAncestry(t *testing.T, path string) string {
	t.Helper()
	fixture, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	// The base resolver accepts any ancestor with a .weft directory. Require
	// both marker paths to be absent above the synthetic project hierarchy.
	for dir := fixture; ; dir = filepath.Dir(dir) {
		for _, name := range []string{".git", ".weft"} {
			path := filepath.Join(dir, name)
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("fixture requires a marker-free temp ancestry; offending path %s (stat error: %v)", path, err)
			}
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	return fixture
}

func storeFixture(t *testing.T) (string, string, string, string) {
	t.Helper()
	fixture := assertMarkerFreeAncestry(t, t.TempDir())
	root := filepath.Join(fixture, "ancestor")
	cwd := filepath.Join(root, "child")
	home := filepath.Join(fixture, "child-home")
	state := filepath.Join(root, ".weft")
	for _, path := range []string{cwd, home, state} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	return cwd, home, state, filepath.Join(state, "sdlc.db")
}

func assertNoScratchStore(t *testing.T, root string) {
	t.Helper()
	for _, name := range []string{"sdlc.db", "quest.db", "daemon.db"} {
		if actual := storeFiles(t, filepath.Join(root, ".weft", name)); len(actual) != 0 {
			t.Errorf("unexpected store under %s: %v", root, actual)
		}
	}
}

func addUserState(t *testing.T, state string) {
	t.Helper()
	for _, path := range []string{"cache", "plugins"} {
		if err := os.Mkdir(filepath.Join(state, path), 0700); err != nil {
			t.Fatal(err)
		}
	}
}

func storeFiles(t *testing.T, db string) []string {
	t.Helper()
	var existing []string
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err := os.Stat(db + suffix); err == nil {
			existing = append(existing, filepath.Base(db)+suffix)
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	return existing
}

func TestProjectCommandWithoutHome(t *testing.T) {
	for _, test := range []struct {
		name    string
		runtime bool
		want    string
	}{
		{name: "explicit-runtime", runtime: true, want: "NO_PROJECT_STORE"},
		{name: "default-runtime", want: "set WEFT_RUNTIME_DIR"},
	} {
		t.Run(test.name, func(t *testing.T) {
			cwd := assertMarkerFreeAncestry(t, t.TempDir())
			cmd := storeCommand(t, cwd, t.TempDir(), "projects", "list")
			cmd.Env = slices.DeleteFunc(cmd.Env, func(entry string) bool {
				// Clear every home source a platform may consult (Windows also has
				// HOMEDRIVE+HOMEPATH), so no home can be derived.
				for _, name := range []string{"HOME=", "USERPROFILE=", "HOMEDRIVE=", "HOMEPATH="} {
					if strings.HasPrefix(entry, name) {
						return true
					}
				}
				return !test.runtime && strings.HasPrefix(entry, "WEFT_RUNTIME_DIR=")
			})
			code, out := runStoreChild(t, cmd)
			if code != 1 {
				t.Errorf("exit = %d, want 1; output = %s", code, out)
			}
			for _, want := range []string{test.want, "HOME could not be resolved", "set HOME", ".weft/project-root"} {
				if !strings.Contains(out, want) {
					t.Errorf("output does not contain %q: %s", want, out)
				}
			}
			if _, err := os.Lstat(filepath.Join(cwd, ".weft")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("expected .weft to remain absent, stat error = %v", err)
			}
		})
	}
}

func TestProjectRootStore(t *testing.T) {
	for _, name := range []string{
		"user-ancestor", "operator-home", "markerless-home", "home-alias", "ambiguous-ancestor",
		"empty", "project-auth", "project-auth-with-user-marker", "legacy-project",
		"user-ancestor-live-store", "user-ancestor-closed-store", "home-git", "home-initialized", "subproject-below-home",
	} {
		t.Run(name, func(t *testing.T) {
			cwd, home, state, db := storeFixture(t)
			switch name {
			case "user-ancestor", "operator-home", "markerless-home", "home-alias", "ambiguous-ancestor":
				switch name {
				case "user-ancestor":
					addUserState(t, state)
					if err := os.WriteFile(filepath.Join(state, "config.json"), []byte(`{"export.enabled":false}`), 0600); err != nil {
						t.Fatal(err)
					}
				case "operator-home":
					addUserState(t, state)
					home = filepath.Dir(state)
				case "markerless-home":
					home = filepath.Dir(state)
					if err := os.Remove(state); err != nil {
						t.Fatal(err)
					}
				case "home-alias":
					alias := filepath.Join(home, "account")
					if err := os.Symlink(filepath.Dir(state), alias); err != nil {
						t.Fatal(err)
					}
					home = alias
				case "ambiguous-ancestor":
					if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
				}
				code, out := runStoreCommand(t, cwd, home, "projects", "create", "--name", "refused")
				files := storeFiles(t, db)
				t.Logf("write exit=%d refused=%t ancestor=%v", code, strings.Contains(out, "NO_PROJECT_STORE"), files)
				assertNoScratchStore(t, cwd)
				assertNoScratchStore(t, home)
				if code != 1 || !strings.Contains(out, "NO_PROJECT_STORE") || len(files) != 0 {
					t.Fatalf("outside project: exit=%d ancestor=%v output=%s", code, files, out)
				}
				if name == "operator-home" {
					runLocalCLIStatus(t, cwd, home)
					if files := storeFiles(t, db); len(files) != 0 {
						t.Fatalf("account auth opened the store: %v", files)
					}
				}
				if name == "user-ancestor" {
					if code, out := runStoreCommand(t, cwd, home, "config", "set", "--user", "export.enabled", "true"); code != 0 {
						t.Fatalf("set user config: exit=%d output=%s", code, out)
					}
					if code, out := runStoreCommand(t, cwd, home, "config", "get", "export.enabled"); code != 0 || strings.TrimSpace(out) != "true" {
						t.Fatalf("user config must win over the skipped ancestor: exit=%d output=%s", code, out)
					}
				}
			case "empty", "project-auth", "project-auth-with-user-marker", "legacy-project":
				if name == "project-auth" || name == "project-auth-with-user-marker" {
					if err := os.WriteFile(filepath.Join(state, "auth.json"), []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
					for _, basename := range []string{"quest.db", "weft.db"} {
						legacy, err := sql.Open("sqlite", filepath.Join(state, basename))
						if err != nil {
							t.Fatal(err)
						}
						_, err = legacy.Exec("CREATE TABLE fixture (id INTEGER)")
						_ = legacy.Close()
						if err != nil {
							t.Fatal(err)
						}
					}
				}
				if name == "legacy-project" {
					if err := os.WriteFile(filepath.Join(state, "config.json"), []byte("{}"), 0600); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(filepath.Join(state, "workflows"), 0700); err != nil {
						t.Fatal(err)
					}
				}
				if name == "project-auth-with-user-marker" {
					addUserState(t, state)
					code, out := runStoreCommand(t, cwd, home, "projects", "create", "--name", "refused")
					t.Logf("auth with user marker exit=%d refused=%t", code, strings.Contains(out, "NO_PROJECT_STORE"))
					if code != 1 || !strings.Contains(out, "NO_PROJECT_STORE") {
						t.Fatalf("auth with user marker: exit=%d output=%s", code, out)
					}
					return
				}
				code, out := runStoreCommand(t, cwd, home, "projects", "create", "--name", "owned")
				files := storeFiles(t, db)
				t.Logf("project write exit=%d ancestor=%v", code, files)
				if code != 0 || !slices.Contains(files, "sdlc.db") {
					t.Fatalf("project write: exit=%d files=%v output=%s", code, files, out)
				}
				code, out = runStoreCommand(t, cwd, home, "projects", "list")
				if code != 0 || !strings.Contains(out, "owned") {
					t.Fatalf("project follow-up: exit=%d output=%s", code, out)
				}
				if name == "empty" {
					marker, err := os.Lstat(filepath.Join(state, "project-root"))
					if err != nil || !marker.Mode().IsRegular() || marker.Size() != 0 {
						t.Errorf("first project write must publish a zero-byte marker: %v, %v", marker, err)
					}
				}
			case "home-git", "home-initialized", "subproject-below-home":
				root := filepath.Dir(state)
				home = root
				if name == "home-git" {
					if out, err := exec.Command("git", "-C", root, "init", "--quiet").CombinedOutput(); err != nil {
						t.Fatalf("git init: %v: %s", err, out)
					}
					addUserState(t, state)
				} else {
					addUserState(t, state)
					if name == "subproject-below-home" {
						root = cwd
						cwd = filepath.Join(root, "nested")
						if err := os.Mkdir(cwd, 0700); err != nil {
							t.Fatal(err)
						}
					}
					if code, out := runStoreCommand(t, root, home, "init"); code != 0 {
						t.Fatalf("init: exit=%d output=%s", code, out)
					}
					marker, err := os.Lstat(filepath.Join(root, ".weft", "project-root"))
					if err != nil || !marker.Mode().IsRegular() || marker.Size() != 0 {
						t.Errorf("init must publish a zero-byte marker: %v, %v", marker, err)
					}
				}
				code, out := runStoreCommand(t, cwd, home, "projects", "create", "--name", "owned")
				files := storeFiles(t, filepath.Join(root, ".weft", "sdlc.db"))
				t.Logf("project write exit=%d project=%v", code, files)
				if code != 0 || !slices.Contains(files, "sdlc.db") {
					t.Fatalf("project write: exit=%d files=%v output=%s", code, files, out)
				}
				assertNoScratchStore(t, cwd)
				if root != home {
					assertNoScratchStore(t, home)
				}
			case "user-ancestor-live-store", "user-ancestor-closed-store":
				if code, out := runStoreCommand(t, cwd, home, "projects", "create", "--name", "seed"); code != 0 {
					t.Fatalf("seed: exit=%d output=%s", code, out)
				}
				if err := os.Remove(filepath.Join(state, "project-root")); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
				addUserState(t, state)
				if name == "user-ancestor-closed-store" {
					if files := storeFiles(t, db); !slices.Equal(files, []string{"sdlc.db"}) {
						t.Fatalf("closed seed must have no sidecars: %v", files)
					}
					before := storeSnapshots(t, db)
					code, out := runStoreCommand(t, cwd, home, "projects", "create", "--name", "refused")
					changed := changedStoreFiles(before, storeSnapshots(t, db))
					t.Logf("closed store exit=%d refused=%t changed=%v stores=%v", code, strings.Contains(out, "NO_PROJECT_STORE"), changed, storeFiles(t, db))
					if code != 1 || !strings.Contains(out, "NO_PROJECT_STORE") || len(changed) != 0 {
						t.Fatalf("closed ancestor store: exit=%d changed=%v output=%s", code, changed, out)
					}
					assertNoScratchStore(t, cwd)
					assertNoScratchStore(t, home)
					return
				}
				dbHandle, err := sql.Open("sqlite", db)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = dbHandle.Close() }()
				dbHandle.SetMaxOpenConns(1)
				var mode string
				if err := dbHandle.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err != nil || mode != "wal" {
					t.Fatalf("enable WAL: mode=%q error=%v", mode, err)
				}
				tx, err := dbHandle.Begin()
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback() }() // The fixture only holds the read lock; nothing is committed.
				var rows int
				if err := tx.QueryRow("SELECT count(*) FROM projects").Scan(&rows); err != nil || rows != 1 {
					t.Fatalf("seed row: count=%d error=%v", rows, err)
				}
				before := storeSnapshots(t, db)
				if files := storeFiles(t, db); !slices.Equal(files, []string{"sdlc.db", "sdlc.db-wal", "sdlc.db-shm"}) {
					t.Fatalf("WAL seed must retain its main, WAL and SHM files: %v", files)
				}
				code, out := runStoreCommand(t, cwd, home, "projects", "create", "--name", "refused")
				changed := changedStoreFiles(before, storeSnapshots(t, db))
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
				if err := dbHandle.QueryRow("SELECT count(*) FROM projects").Scan(&rows); err != nil {
					t.Fatal(err)
				}
				t.Logf("write exit=%d refused=%t changed=%v rows=%d", code, strings.Contains(out, "NO_PROJECT_STORE"), changed, rows)
				assertNoScratchStore(t, cwd)
				assertNoScratchStore(t, home)
				if code != 1 || !strings.Contains(out, "NO_PROJECT_STORE") || len(changed) != 0 || rows != 1 {
					t.Fatalf("ancestor store: exit=%d changed=%v rows=%d output=%s", code, changed, rows, out)
				}
			}
		})
	}
}

func TestOutsideProjectCLIStore(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
	}{
		{name: "read", args: []string{"projects", "list"}},
		{name: "write", args: []string{"projects", "create", "--name", "refused"}},
		{name: "quest", args: []string{"quest-migrate"}},
		{name: "worker", args: []string{"worker", "start"}},
		{name: "project-config", args: []string{"config", "set", "process", "default"}},
		{name: "explicit-flag", args: []string{"projects", "create", "--name", "refused"}},
		{name: "legacy-env", args: []string{"projects", "create", "--name", "refused"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			cwd, _, state, db := storeFixture(t)
			home := filepath.Dir(state)
			addUserState(t, state)
			args := test.args
			if test.name == "explicit-flag" {
				args = append([]string{"--db", db}, args...)
			}
			cmd := storeCommand(t, cwd, home, args...)
			if test.name == "legacy-env" {
				cmd.Env = append(cmd.Env, "WEFT_DB="+db)
			}
			code, out := runStoreChild(t, cmd)
			refused := strings.Contains(out, "NO_PROJECT_STORE")
			t.Logf("CLI exit=%d refused=%t home=%v", code, refused, storeFiles(t, db))
			if code != 1 || !refused || !strings.Contains(out, "If HOME intentionally serves as your project, run `weft init` there once. Existing configuration and data are preserved.") {
				t.Errorf("outside-project CLI: exit=%d output=%s", code, out)
			}
			if test.name == "legacy-env" && !strings.Contains(out, "Remove WEFT_DB") {
				t.Errorf("missing legacy entry guidance: %s", out)
			}
			assertNoScratchStore(t, cwd)
			assertNoScratchStore(t, home)
		})
	}
	t.Run("independent-commands", func(t *testing.T) {
		cwd, _, state, _ := storeFixture(t)
		home := filepath.Dir(state)
		addUserState(t, state)
		for _, command := range [][]string{{"docs", "list"}, {"config", "list"}, {"--help"}} {
			if code, out := runStoreCommand(t, cwd, home, command...); code != 0 {
				t.Errorf("%v: exit=%d output=%s", command, code, out)
			}
		}
		runLocalCLIStatus(t, cwd, home)
		assertNoScratchStore(t, cwd)
		assertNoScratchStore(t, home)
		t.Log("independent commands reached their normal responses without a store")
	})
}

type storeSnapshot struct {
	info os.FileInfo
	body string
}

func changedStoreFiles(before, after []storeSnapshot) []string {
	var changed []string
	for n, snapshot := range before {
		later := after[n]
		switch {
		case snapshot.info == nil && later.info != nil:
			changed = append(changed, later.info.Name())
		case snapshot.info != nil &&
			(later.info == nil || !os.SameFile(snapshot.info, later.info) ||
				!snapshot.info.ModTime().Equal(later.info.ModTime()) || snapshot.info.Mode() != later.info.Mode() ||
				snapshot.body != later.body):
			changed = append(changed, snapshot.info.Name())
		}
	}
	return changed
}

func storeSnapshots(t *testing.T, db string) []storeSnapshot {
	t.Helper()
	var snapshots []storeSnapshot
	for _, path := range []string{db, db + "-wal", db + "-shm", db + "-journal"} {
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			snapshots = append(snapshots, storeSnapshot{})
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		snapshots = append(snapshots, storeSnapshot{info: info, body: string(body)})
	}
	return snapshots
}

func TestOutsideProjectMCPStore(t *testing.T) {
	requireMCPStoreHandleObservation(t)
	for _, legacy := range []bool{false, true} {
		name := "default"
		if legacy {
			name = "legacy-selection"
		}
		t.Run(name, func(t *testing.T) {
			t.Run("absent", func(t *testing.T) { checkOutsideProjectMCP(t, legacy, false) })
			t.Run("seeded", func(t *testing.T) { checkOutsideProjectMCP(t, legacy, true) })
		})
	}
}

func checkOutsideProjectMCP(t *testing.T, legacy, seeded bool) {
	t.Helper()
	cwd, privateHome, state, db := storeFixture(t)
	if seeded {
		if code, out := runStoreCommand(t, cwd, privateHome, "projects", "create", "--name", "seed"); code != 0 {
			t.Fatalf("seed: exit=%d output=%s", code, out)
		}
		if err := os.Remove(filepath.Join(state, "project-root")); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	before := storeSnapshots(t, db)
	home := filepath.Dir(state)
	addUserState(t, state)
	cmd := storeCommand(t, cwd, home, "mcp")
	if legacy {
		cmd.Env = append(cmd.Env, "WEFT_DB="+db)
	}
	session := startStoreMCP(t, cmd)
	for _, tool := range []string{"docs", "auth", "config"} {
		action := "list"
		if tool == "auth" {
			action = "status"
		}
		result := session.rpc(t, "tools/call", map[string]any{"name": tool, "arguments": map[string]string{"action": action}})
		if strings.Contains(string(result), `"isError":true`) {
			t.Errorf("independent %s: %s", tool, result)
		}
	}
	assertMCPStoreHandles(t, cmd.Process.Pid, db)
	for _, request := range []struct{ tool, action string }{
		{tool: "projects", action: "list"},
		{tool: "projects", action: "create"},
		{tool: "quest", action: "list"},
		{tool: "daemon", action: "queue"},
	} {
		args := map[string]string{"action": request.action}
		if request.action == "create" {
			args["name"] = "refused"
		}
		result := string(session.rpc(t, "tools/call", map[string]any{"name": request.tool, "arguments": args}))
		changed := changedStoreFiles(before, storeSnapshots(t, db))
		t.Logf("MCP %s %s refused=%t changed=%v stores=%v", request.tool, request.action, strings.Contains(result, "NO_PROJECT_STORE"), changed, storeFiles(t, db))
		if !strings.Contains(result, `"isError":true`) || !strings.Contains(result, "NO_PROJECT_STORE") || len(changed) != 0 {
			t.Errorf("outside-project MCP %s %s: changed=%v result=%s", request.tool, request.action, changed, result)
		}
		if legacy && !strings.Contains(result, "Remove WEFT_DB") {
			t.Errorf("missing legacy entry guidance: %s", result)
		}
		assertMCPStoreHandles(t, cmd.Process.Pid, db)
	}
	assertNoScratchStore(t, cwd)
}

func startStoreMCP(t *testing.T, cmd *exec.Cmd) *precedenceMCP {
	t.Helper()
	cmd.Env = append(cmd.Env, "WEFT_MCP_DISABLE_STALENESS_CHECK=1")
	session := &precedenceMCP{cmd: cmd, frames: make(chan []byte, 64)}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	session.input = in
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	session.captureStderr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = in.Close()
		if err := cmd.Wait(); err != nil && !session.dumped {
			t.Error(err)
		}
	})
	go func() {
		defer close(session.frames)
		scanner := bufio.NewScanner(out)
		scanner.Buffer(make([]byte, 4096), 1<<20)
		for scanner.Scan() {
			session.frames <- append([]byte(nil), scanner.Bytes()...)
		}
	}()
	session.rpc(t, "initialize", map[string]any{
		"protocolVersion": "2024-11-05", "capabilities": map[string]any{},
		"clientInfo": map[string]string{"name": "store-fixture", "version": "1"},
	})
	if err := json.NewEncoder(in).Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
		t.Fatal(err)
	}
	return session
}
