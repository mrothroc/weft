package processtest

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func TestStorageReadCLI(t *testing.T) {
	cliartifact.ParallelProcessParent(t)
	sharedCache := cliartifact.WarmStorageCache(t)
	for _, route := range []string{"execute", "init-only"} {
		t.Run(route, func(t *testing.T) {
			cliartifact.ParallelProcessParent(t)
			homes, runtimes := map[string]string{}, map[string]string{}
			var stateMu sync.Mutex
			storageHome := func(root string) string { stateMu.Lock(); defer stateMu.Unlock(); return homes[root] }
			newChild := func(t *testing.T, root, mode string, extraEnv []string, args ...string) (*exec.Cmd, context.CancelFunc) {
				t.Helper()
				exe, err := cliartifact.CLIExecutable()
				if err != nil {
					t.Fatal(err)
				}
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				childArgs := append([]string{"-test.run=^TestStorageReadCLIChild$", "--"}, args...)
				child := exec.CommandContext(ctx, exe, childArgs...)
				child.Dir = root
				for _, entry := range os.Environ() {
					if !strings.HasPrefix(entry, "WEFT_") && !strings.HasPrefix(entry, "HOME=") {
						child.Env = append(child.Env, entry)
					}
				}
				var home, runtimeDir string
				func() {
					stateMu.Lock()
					defer stateMu.Unlock()
					home = homes[root]
					if home == "" {
						home = t.TempDir()
						homes[root] = home
					}
					if err := os.MkdirAll(home, 0755); err != nil {
						t.Fatal(err)
					}
					runtimeDir = runtimes[root]
					if runtimeDir == "" {
						runtimeDir = t.TempDir()
						runtimes[root] = runtimeDir
					}
					if err := os.Chmod(runtimeDir, 0700); err != nil {
						t.Fatal(err)
					}
				}()
				cache := filepath.Join(root, "cache")
				if cliartifact.StorageCacheEligible(t.Name()) {
					cache = sharedCache
				}
				child.Env = append(child.Env, "HOME="+home, "WEFT_HOME="+filepath.Join(home, ".weft"), "WEFT_RUNTIME_DIR="+runtimeDir, "WEFT_API_URL=", "WEFT_BUNDLED_PLUGIN_CACHE="+cache, "WEFT_STORAGE_TEST_CHILD="+mode)
				child.Env = append(child.Env, extraEnv...)
				return child, cancel
			}
			runCaptured := func(t *testing.T, root, mode string, extraEnv []string, args ...string) (string, string, int) {
				t.Helper()
				child, cancel := newChild(t, root, mode, extraEnv, args...)
				defer cancel()
				var stdout, stderr bytes.Buffer
				child.Stdout, child.Stderr = &stdout, &stderr
				err := child.Run()
				code := 0
				if err != nil {
					if child.ProcessState == nil {
						t.Fatal(err)
					}
					code = child.ProcessState.ExitCode()
				}
				t.Logf("weft %s => exit=%d stdout=%s stderr=%s", strings.Join(args, " "), code, stdout.String(), stderr.String())
				return stdout.String(), stderr.String(), code
			}
			runWithEnv := func(t *testing.T, root, mode string, extraEnv []string, args ...string) (string, int) {
				t.Helper()
				stdout, stderr, code := runCaptured(t, root, mode, extraEnv, args...)
				return stdout + stderr, code
			}
			run := func(t *testing.T, root, mode string, args ...string) (string, int) {
				t.Helper()
				return runWithEnv(t, root, mode, nil, args...)
			}
			fixture := func(t *testing.T) (string, string) {
				t.Helper()
				root := t.TempDir()
				if err := os.Mkdir(filepath.Join(root, ".weft"), 0755); err != nil {
					t.Fatal(err)
				}
				return root, filepath.Join(root, ".weft", "sdlc.db")
			}
			gitFixture := func(t *testing.T) (string, string) {
				t.Helper()
				parent := t.TempDir()
				parent, err := filepath.EvalSymlinks(parent)
				if err != nil {
					t.Fatal(err)
				}
				// An owned ancestor marker prevents accidental discovery of a
				// shared temporary-directory store. The Git marker selects root.
				if err := os.Mkdir(filepath.Join(parent, ".weft"), 0755); err != nil {
					t.Fatal(err)
				}
				root := filepath.Join(parent, "project")
				if err := os.Mkdir(root, 0755); err != nil {
					t.Fatal(err)
				}
				if out, err := exec.Command("git", "-C", root, "init", "--quiet").CombinedOutput(); err != nil {
					t.Fatalf("git init: %v: %s", err, out)
				}
				return root, filepath.Join(root, ".weft", "sdlc.db")
			}
			initializedFixture := func(t *testing.T) (string, string) {
				t.Helper()
				root, db := gitFixture(t)
				if out, code := run(t, root, route, "init"); code != 0 || !strings.Contains(out, "Initialized weft project") {
					t.Fatalf("init: exit=%d output=%s", code, out)
				}
				if _, err := os.Stat(filepath.Join(root, ".weft", "config.json")); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(db); !os.IsNotExist(err) {
					t.Fatalf("init materialized store: %v", err)
				}
				return root, db
			}
			t.Run("initialized-store-selection", func(t *testing.T) {
				cliartifact.ParallelProcess(t)
				root, db := initializedFixture(t)
				before, err := os.ReadDir(filepath.Dir(db))
				if err != nil {
					t.Fatal(err)
				}
				for _, tc := range []struct {
					name, path string
					args, env  []string
				}{
					{"default", db, []string{"projects", "list"}, nil},
					{"explicit-canonical", db, []string{"--db", db, "projects", "list"}, nil},
					{"relative-canonical", db, []string{"--db", ".weft/sdlc.db", "projects", "list"}, nil},
					{"env-canonical", db, []string{"projects", "list"}, []string{"WEFT_DB=" + db}},
					{"typo", db + "b", []string{"--db", ".weft/sdlc.dbb", "projects", "list"}, nil},
				} {
					t.Run(tc.name, func(t *testing.T) {
						out, code := runWithEnv(t, root, route, tc.env, tc.args...)
						if tc.name == "typo" {
							if code == 0 {
								t.Errorf("non-canonical read accepted: exit=%d output=%s", code, out)
							}
							if !strings.Contains(out, tc.path) || !strings.Contains(out, "the canonical store is "+strconv.Quote(db)) {
								t.Errorf("refusal omits selected/canonical paths: %s", out)
							}
						} else {
							if code != 0 {
								t.Errorf("canonical read refused: exit=%d output=%s", code, out)
							}
							if !strings.Contains(out, "(no items)") || !strings.Contains(out, "weft projects create") {
								t.Errorf("empty discovery lacks catalog/guidance: %s", out)
							}
						}
						if strings.Contains(out, "Plugin startup candidate inventory:") {
							t.Errorf("expected condition printed inventory: %s", out)
						}
						if _, err := os.Stat(tc.path); !os.IsNotExist(err) {
							t.Errorf("canonical read materialized store: %s (stat=%v)", tc.path, err)
						}
					})
				}
				if _, err := os.Stat(db); !os.IsNotExist(err) {
					t.Errorf("canonical read materialized store: %s (stat=%v)", db, err)
				}
				after, err := os.ReadDir(filepath.Dir(db))
				if err != nil {
					t.Fatal(err)
				}
				if !slices.EqualFunc(before, after, func(a, b os.DirEntry) bool { return a.Name() == b.Name() }) {
					t.Errorf("empty reads changed .weft entries: before %v, after %v", before, after)
				}
			})
			t.Run("canonical-without-marker", func(t *testing.T) {
				cliartifact.ParallelProcess(t)
				root, db := fixture(t)
				stdout, stderr, code := runCaptured(t, root, route, nil, "--db", db, "projects", "list")
				want := fmt.Sprintf("store %q does not exist and this project is not initialized (no .weft/config.json): run weft init", db)
				if code != 1 || !strings.Contains(stderr, want) || strings.Count(stderr, db) != 1 {
					t.Fatalf("wrong uninitialized refusal: exit=%d stdout=%q stderr=%q; want %s once", code, stdout, stderr, want)
				}
				if strings.Contains(stdout+stderr, "Plugin startup candidate inventory:") {
					t.Fatal("expected refusal printed inventory")
				}
				if _, err := os.Stat(db); !os.IsNotExist(err) {
					t.Fatalf("refusal created store: %v", err)
				}
			})
			t.Run("non-init-git-characterization", func(t *testing.T) {
				cliartifact.ParallelProcess(t)
				root, db := gitFixture(t)
				out, code := run(t, root, route, "projects", "list")
				if _, err := os.Stat(db); code != 1 || !strings.Contains(out, "no weft project found\nTry: weft init") || !os.IsNotExist(err) {
					t.Fatalf("non-init read: exit=%d output=%q stat=%v", code, out, err)
				}
				if strings.Contains(out, "weft projects create") || strings.Contains(out, "plugin build-version check:") || strings.Contains(out, "Plugin startup candidate inventory:") {
					t.Fatalf("non-init read gained guidance or diagnostics: %q", out)
				}
				if _, err := os.Stat(filepath.Join(root, ".weft")); !os.IsNotExist(err) {
					t.Fatalf("non-init read created marker: %v", err)
				}
			})
			for _, args := range [][]string{{"tasks", "list"}, {"tasks", "get", "--id", "123"}, {"projects", "list"}} {
				t.Run("missing-"+strings.Join(args[:2], "-"), func(t *testing.T) {
					cliartifact.ParallelProcess(t)
					root, db := fixture(t)
					out, code := run(t, root, route, append([]string{"--db", db}, args...)...)
					_, statErr := os.Stat(db)
					if code == 0 || !strings.Contains(out, db) || strings.Contains(out, "(no items)") || !os.IsNotExist(statErr) {
						t.Fatalf("missing-store read: exit=%d output=%q file-created=%t; want nonzero, path, and no file", code, out, statErr == nil)
					}
				})
			}
			for _, command := range [][]string{{"tasks", "list"}, {"projects", "create"}} {
				for _, flag := range []string{"--help", "-h", "--help=true"} {
					t.Run("help-"+strings.Join(command, "-")+"-"+flag, func(t *testing.T) {
						root, db := fixture(t)
						args := append([]string{"--db", db}, command...)
						out, code := run(t, root, route, append(args, flag)...)
						_, statErr := os.Stat(db)
						t.Logf("help: exit=%d help-printed=%t file-created=%t", code, strings.Contains(out, "Usage:"), statErr == nil)
						if code != 0 || !strings.Contains(out, "Usage:") || !strings.Contains(out, "weft "+strings.Join(command, " ")) || !os.IsNotExist(statErr) {
							t.Fatalf("help: exit=%d output=%q stat=%v", code, out, statErr)
						}
					})
				}
			}
			t.Run("help-and-read-leave-directory-empty", func(t *testing.T) {
				cliartifact.ParallelProcess(t)
				root, db := fixture(t)
				assertEmpty := func(command string) {
					t.Helper()
					entries, err := os.ReadDir(filepath.Dir(db))
					if err != nil || len(entries) != 0 {
						t.Errorf("%s: .weft must remain empty: %v, %v", command, entries, err)
					}
				}
				for _, command := range [][]string{
					{"tasks", "list", "--help"}, {"projects", "create", "--help"},
					{"tasks", "help"}, {"projects", "help"}, {"tasks"}, {"help", "tasks"},
				} {
					out, code := run(t, root, route, append([]string{"--db", db}, command...)...)
					_, statErr := os.Stat(db)
					t.Logf("%s: exit=%d help=%t store-created=%t", strings.Join(command, " "), code, strings.Contains(out, "Usage:"), statErr == nil)
					if code != 0 || !strings.Contains(out, "Usage:") || !os.IsNotExist(statErr) {
						t.Errorf("help/usage: exit=%d stat=%v", code, statErr)
					}
					assertEmpty(strings.Join(command, " "))
				}
				out, code := run(t, root, route, "--db", db, "tasks", "list")
				if code == 0 || !strings.Contains(out, db) {
					t.Errorf("real read: exit=%d output=%s", code, out)
				}
				assertEmpty("tasks list")
			})
			for _, variant := range []struct {
				prefix  string
				fixture func(*testing.T) (string, string)
			}{
				{"", fixture},
				{"initialized-", initializedFixture},
			} {
				t.Run(variant.prefix+"write-creates", func(t *testing.T) {
					cliartifact.ParallelProcess(t)
					root, db := variant.fixture(t)
					out, code := run(t, root, route, "--db", db, "projects", "create", "--name", "regression")
					if _, err := os.Stat(db); code != 0 || err != nil {
						t.Fatalf("write: exit=%d output=%s stat=%v", code, out, err)
					}
					if variant.prefix != "" {
						if out, code := run(t, root, route, "--db", db, "projects", "list"); code != 0 || !strings.Contains(out, "regression") {
							t.Fatalf("read after write: exit=%d output=%s", code, out)
						}
					}
				})
				t.Run(variant.prefix+"quest-does-not-create", func(t *testing.T) {
					cliartifact.ParallelProcess(t)
					if route == "init-only" {
						t.Skip("quest catalog is registered by early application boot; covered through Execute")
					}
					root, db := variant.fixture(t)
					out, code := run(t, root, route, "--db", db, "quest", "status")
					if _, err := os.Stat(db); code != 0 || !os.IsNotExist(err) {
						t.Fatalf("quest: exit=%d output=%s stat=%v", code, out, err)
					}
				})
				t.Run(variant.prefix+"existing-empty", func(t *testing.T) {
					cliartifact.ParallelProcess(t)
					root, db := variant.fixture(t)
					if out, code := run(t, root, "empty", "--db", db, "projects", "create"); code != 0 {
						t.Fatalf("fixture: %s", out)
					}
					if _, err := os.Stat(db); err != nil {
						t.Fatal(err)
					}
					for _, args := range [][]string{{"tasks", "list", "--all-projects"}, {"projects", "list"}} {
						out, code := run(t, root, route, append([]string{"--db", db}, args...)...)
						if code != 0 || !strings.Contains(out, "(no items)") {
							t.Fatalf("empty: exit=%d output=%s", code, out)
						}
					}
				})
			}
			t.Run("read-verb-parity", func(t *testing.T) {
				cliartifact.ParallelProcessParent(t)
				missing, db := initializedFixture(t)
				existing, edb := initializedFixture(t)
				if out, code := run(t, existing, "empty", "--db", edb, "projects", "create"); code != 0 {
					t.Fatalf("empty fixture: %s", out)
				}
				if _, err := os.Stat(edb); err != nil {
					t.Fatalf("migrated empty control missing: %v", err)
				}
				errorText := func(stderr string) string {
					lines := strings.Split(stderr, "\n")
					for i, line := range lines {
						if strings.HasPrefix(line, "Error:") || strings.HasPrefix(line, "plugin ") || strings.HasPrefix(line, "{") {
							return strings.Join(lines[i:], "\n")
						}
					}
					return stderr
				}
				for _, entity := range []string{"projects", "tasks", "releases", "epics", "journeys"} {
					variants := [][]string{{"list"}, {"get", "--id", "unknown"}}
					if entity != "projects" {
						variants = append(variants, []string{"list", "--all-projects"}, []string{"list", "--project-id", "unknown"})
					}
					for _, args := range variants {
						t.Run(entity+"-"+strings.Join(args, "-"), func(t *testing.T) {
							cliartifact.ParallelProcess(t)
							command := append([]string{entity}, args...)
							mo, me, mc := runCaptured(t, missing, route, nil, command...)
							eo, ee, ec := runCaptured(t, existing, route, nil, command...)
							if args[0] == "get" && (ec == 0 || !strings.Contains(strings.ToLower(ee), "not found")) {
								t.Fatalf("empty control did not reach GET not-found: (%d,%q,%q)", ec, eo, ee)
							}
							if mc != ec || mo != eo || errorText(me) != errorText(ee) {
								t.Errorf("read parity differs: missing=(%d,%q,%q) existing=(%d,%q,%q)", mc, mo, me, ec, eo, ee)
							}
							if strings.Contains(me, "Plugin startup candidate inventory:") {
								t.Errorf("read printed startup inventory: %s", me)
							}
							if _, err := os.Stat(db); !os.IsNotExist(err) {
								t.Errorf("read materialized store: %v", err)
							}
						})
					}
				}
			})
			if route == "execute" {
				t.Run("genuine-plugin-startup-failure", func(t *testing.T) {
					cliartifact.ParallelProcess(t)
					root, _ := initializedFixture(t)
					dir := filepath.Join(root, ".weft", "plugins", "weft-local")
					if err := os.MkdirAll(dir, 0700); err != nil {
						t.Fatal(err)
					}
					manifest := []byte("name: weft-local\nversion: 1.0.0\ntransport: stdio\nbinary: missing-executable\nconsumes_local_store: true\ncomponents:\n  storage:\n    enabled: true\n")
					if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), manifest, 0600); err != nil {
						t.Fatal(err)
					}
					out, code := run(t, root, route, "projects", "list")
					if code == 0 || !strings.Contains(out, "plugin build-version check:") || !strings.Contains(out, "weft-local") {
						t.Fatalf("genuine startup failure lost diagnostics: exit=%d output=%s", code, out)
					}
				})
				t.Run("existing-store-failures", func(t *testing.T) {
					cliartifact.ParallelProcess(t)
					for _, name := range []string{"permission-denied", "corrupt", "incompatible-lineage", "newer-schema"} {
						t.Run(name, func(t *testing.T) {
							root, db := initializedFixture(t)
							if out, code := run(t, root, "empty", "--db", db, "projects", "create"); code != 0 {
								t.Fatal(out)
							}
							switch name {
							case "permission-denied":
								if err := os.Chmod(db, 0000); err != nil {
									t.Fatal(err)
								}
								t.Cleanup(func() {
									if err := os.Chmod(db, 0600); err != nil {
										t.Errorf("restore store permissions: %v", err)
									}
								})
								f, err := os.Open(db)
								if err == nil {
									if closeErr := f.Close(); closeErr != nil {
										t.Errorf("close permission probe: %v", closeErr)
									}
									t.Fatal("fixture did not experience permission denial")
								}
								if !os.IsPermission(err) {
									t.Fatalf("not permission denial: %v", err)
								}
							case "corrupt":
								if err := os.WriteFile(db, []byte("invalid database bytes"), 0600); err != nil {
									t.Fatal(err)
								}
							default:
								conn, err := sql.Open("sqlite", db)
								if err != nil {
									t.Fatal(err)
								}
								if name == "newer-schema" {
									_, err = conn.Exec(`UPDATE _weft_meta SET value=CAST(value AS INTEGER)+1 WHERE key='schema_version'`)
								} else {
									_, err = conn.Exec(`DROP TABLE task_status_log`)
									if err == nil {
										_, err = conn.Exec(`CREATE TABLE task_status_log(id TEXT, task_id TEXT, old_status TEXT, new_status TEXT)`)
									}
								}
								if closeErr := conn.Close(); closeErr != nil {
									t.Errorf("close fixture database: %v", closeErr)
								}
								if err != nil {
									t.Fatal(err)
								}
							}
							out, code := run(t, root, route, "projects", "list")
							if code == 0 || strings.Contains(out, "(no items)") {
								t.Fatalf("existing broken store hidden: exit=%d output=%s", code, out)
							}
							if _, err := os.Stat(db); err != nil {
								t.Fatalf("existing store disappeared: %v", err)
							}
						})
					}
				})
				t.Run("explicit-typo-write", func(t *testing.T) {
					cliartifact.ParallelProcess(t)
					root, canonical := initializedFixture(t)
					selected := canonical + "b"
					out, code := run(t, root, route, "--db", selected, "projects", "create", "--name", "typo-write")
					if info, err := os.Stat(selected); code != 0 || err != nil || info.Size() == 0 {
						t.Fatalf("selected write: rc=%d stat=%v out=%s", code, err, out)
					}
					if _, err := os.Stat(canonical); !os.IsNotExist(err) {
						t.Fatalf("alternate write created canonical file: %v", err)
					}
					if out, code := run(t, root, route, "--db", selected, "projects", "list"); code != 0 || !strings.Contains(out, "typo-write") {
						t.Fatalf("read after alternate write: rc=%d out=%s", code, out)
					}
				})
				for _, name := range []string{"canonical-stays-absent", "typo-refuses", "canonical-live-read", "canonical-first-write", "direct-typo-refuses", "default-canonical-first-write", "uninitialized-canonical-refuses"} {
					t.Run("mcp-installed-"+name, func(t *testing.T) {
						root, db := initializedFixture(t)
						if name == "uninitialized-canonical-refuses" {
							if err := os.Remove(filepath.Join(root, ".weft", "config.json")); err != nil {
								t.Fatal(err)
							}
						}
						if strings.Contains(name, "typo") {
							db += "b"
						}
						if out, code := runWithEnv(t, root, route, []string{plugin.StoreAbsentReadsEnvKey + "=1"}, "install", "--client", "cursor", "--scope", "user", "--install-db", db); code != 0 {
							t.Fatalf("install: exit=%d output=%s", code, out)
						}
						data, err := os.ReadFile(filepath.Join(storageHome(root), ".cursor", "mcp.json"))
						if err != nil {
							t.Fatal(err)
						}
						var installed struct {
							Servers map[string]struct {
								Args []string          `json:"args"`
								Env  map[string]string `json:"env"`
							} `json:"mcpServers"`
						}
						if err := json.Unmarshal(data, &installed); err != nil {
							t.Fatal(err)
						}
						env := installed.Servers["weft"].Env
						if _, persisted := env[plugin.StoreAbsentReadsEnvKey]; persisted {
							t.Fatal("installer persisted the host read grant")
						}
						mcpArgs := installed.Servers["weft"].Args
						if _, persisted := env["WEFT_DB"]; persisted || !slices.Equal(mcpArgs, []string{"--db", db, "mcp"}) {
							t.Fatalf("installed store selection: args=%v env=%v", mcpArgs, env)
						}
						if _, err := os.Stat(db); !os.IsNotExist(err) {
							t.Fatalf("install created store: %v", err)
						}
						var extraEnv []string
						for key, value := range env {
							extraEnv = append(extraEnv, key+"="+value)
						}
						extraEnv = append(extraEnv, "WEFT_MCP_DISABLE_STALENESS_CHECK=1")
						if name == "default-canonical-first-write" {
							extraEnv = []string{"WEFT_MCP_DISABLE_STALENESS_CHECK=1"}
							mcpArgs = []string{"mcp"}
						}
						if name == "direct-typo-refuses" {
							extraEnv = []string{"WEFT_MCP_DISABLE_STALENESS_CHECK=1"}
							mcpArgs = []string{"--db", db, "mcp"}
						}
						child, cancel := newChild(t, root, route, extraEnv, mcpArgs...)
						session := &precedenceMCP{cmd: child, frames: make(chan []byte, 64)}
						session.input, err = child.StdinPipe()
						if err != nil {
							cancel()
							t.Fatal(err)
						}
						output, err := child.StdoutPipe()
						if err != nil {
							cancel()
							t.Fatal(err)
						}
						log, err := os.CreateTemp(t.TempDir(), "mcp-stderr")
						if err != nil {
							cancel()
							t.Fatal(err)
						}
						child.Stderr = log
						session.captureStderr()
						if err := child.Start(); err != nil {
							cancel()
							t.Fatal(err)
						}
						t.Cleanup(func() {
							defer cancel()
							if err := session.input.Close(); err != nil {
								t.Errorf("close MCP stdin: %v", err)
							}
							if err := child.Wait(); err != nil && !session.dumped {
								t.Errorf("MCP child failed: %v", err)
							}
							if err := log.Close(); err != nil {
								t.Errorf("close MCP stderr log: %v", err)
							}
							if t.Failed() {
								raw, err := os.ReadFile(log.Name())
								if err != nil {
									t.Errorf("read MCP stderr log: %v", err)
								}
								t.Logf("MCP stderr: %s", raw)
							}
						})
						go func() {
							defer close(session.frames)
							scanner := bufio.NewScanner(output)
							scanner.Buffer(make([]byte, 4096), 1024*1024)
							for scanner.Scan() {
								session.frames <- append([]byte(nil), scanner.Bytes()...)
							}
						}()
						session.rpc(t, "initialize", map[string]any{"protocolVersion": "2024-11-05", "capabilities": map[string]any{}, "clientInfo": map[string]any{"name": "store-proof", "version": "1"}})
						assertAbsent := func(stage string) {
							for _, path := range []string{db, db + "-wal", db + "-shm", filepath.Join(root, ".weft", "sdlc.db")} {
								if _, err := os.Stat(path); !os.IsNotExist(err) {
									t.Fatalf("MCP %s materialized store before any tool or write: %s stat=%v", stage, path, err)
								}
							}
						}
						assertAbsent("boot")
						if err := json.NewEncoder(session.input).Encode(map[string]any{"jsonrpc": "2.0", "method": "notifications/initialized"}); err != nil {
							t.Fatal(err)
						}
						call := func(action string, extra map[string]any) json.RawMessage {
							args := map[string]any{"action": action}
							for k, v := range extra {
								args[k] = v
							}
							return session.rpc(t, "tools/call", map[string]any{"name": "projects", "arguments": args})
						}
						if strings.Contains(name, "typo") || name == "uninitialized-canonical-refuses" {
							for i := 0; i < 2; i++ {
								result := call("list", nil)
								var envelope struct {
									IsError bool `json:"isError"`
									Content []struct {
										Text string `json:"text"`
									} `json:"content"`
								}
								if err := json.Unmarshal(result, &envelope); err != nil {
									t.Fatal(err)
								}
								var message string
								for _, block := range envelope.Content {
									message += block.Text
								}
								if !envelope.IsError || !strings.Contains(message, db) || !strings.Contains(message, filepath.Join(root, ".weft", "sdlc.db")) || !strings.Contains(message, "does not exist") {
									t.Fatalf("MCP typo read did not report both paths: %s", result)
								}
								if name == "uninitialized-canonical-refuses" && !strings.Contains(message, "run weft init") {
									t.Fatalf("uninitialized read lacks init remedy: %s", result)
								}
								assertAbsent("read")
							}

							independent := session.rpc(t, "tools/call", map[string]any{"name": "auth", "arguments": map[string]string{"action": "status"}})
							if strings.Contains(string(independent), `"isError":true`) || strings.Contains(string(independent), "initializing application") {
								t.Fatalf("store-independent auth failed on same server: %s", independent)
							}
							assertAbsent("independent-tool")
							created := call("create", map[string]any{"name": "after-refusal"})
							if strings.Contains(string(created), `"isError":true`) {
								t.Fatalf("write after refusal failed: %s", created)
							}
							if info, err := os.Stat(db); err != nil || info.Size() == 0 {
								t.Fatalf("write after refusal did not create selected store: %v", err)
							}
							if final := call("list", nil); strings.Contains(string(final), `"isError":true`) || !strings.Contains(string(final), "after-refusal") {
								t.Fatalf("read cached refusal after write: %s", final)
							}
							if strings.Contains(name, "typo") {
								if _, err := os.Stat(filepath.Join(root, ".weft", "sdlc.db")); !os.IsNotExist(err) {
									t.Fatalf("typo write created canonical file: %v", err)
								}
							}
							return
						}
						independent := session.rpc(t, "tools/call", map[string]any{"name": "auth", "arguments": map[string]string{"action": "status"}})
						if strings.Contains(string(independent), `"isError":true`) {
							t.Fatalf("canonical independent tool failed: %s", independent)
						}
						assertAbsent("independent-tool")
						initial := call("list", nil)
						if !strings.Contains(string(initial), "weft projects create") || strings.Contains(string(initial), `"isError":true`) {
							t.Fatalf("MCP empty read lacks guidance: %s", initial)
						}
						if _, err := os.Stat(db); !os.IsNotExist(err) {
							t.Fatalf("MCP read materialized store: %v", err)
						}
						if name != "canonical-live-read" {
							created := call("create", map[string]any{"name": "first-mcp-write"})
							if strings.Contains(string(created), `"isError":true`) {
								t.Fatalf("first MCP write failed: %s", created)
							}
							info, err := os.Stat(db)
							if err != nil || info.Size() == 0 {
								t.Fatalf("first MCP write did not materialize store: %v", err)
							}
							if final := call("list", nil); !strings.Contains(string(final), "first-mcp-write") {
								t.Fatalf("first MCP write not persisted: %s", final)
							}
							return
						}
						out, stderr, code := runCaptured(t, root, route, nil, "projects", "create", "--name", "external-proof")
						if code != 0 {
							t.Fatalf("external write: %s %s", out, stderr)
						}
						var project struct {
							ID string `json:"id"`
						}
						if err := json.Unmarshal([]byte(out), &project); err != nil || project.ID == "" {
							t.Fatalf("external write returned no ID: %s (err=%v)", out, err)
						}
						later := call("list", nil)
						if !strings.Contains(string(later), "external-proof") || !strings.Contains(string(later), project.ID) {
							t.Fatalf("MCP cached absence: %s", later)
						}
						created := call("create", map[string]any{"name": "mcp-proof"})
						if strings.Contains(string(created), `"isError":true`) {
							t.Fatalf("MCP write failed: %s", created)
						}
						if final := call("list", nil); !strings.Contains(string(final), "mcp-proof") {
							t.Fatalf("MCP write not visible: %s", final)
						}
					})
				}
			}
		})
	}
}
