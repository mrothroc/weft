package processtest

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/gotestenv"
)

const executionCredentialCanary = "synthetic-issued-token-123"

func setExecutionCredentialRuntime(t *testing.T) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_RUNTIME_DIR", directory)
}

// Existing CLI isolation helpers also change working directory or stub engines.
// Preserve Go cache resolution here before giving these build tests their HOME.
func isolateExecutionCredentialBuild(t *testing.T) {
	t.Helper()
	for _, key := range []string{"GOMODCACHE", "GOCACHE"} {
		command := cliartifact.OwnedGoCommand(t, nil, "env", key)
		command.Env = gotestenv.NoTelemetry(t, os.Environ(), "")
		value, err := command.Output()
		if err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, strings.TrimSpace(string(value)))
	}
	t.Setenv("HOME", t.TempDir())
	setExecutionCredentialRuntime(t)
}

func executionCredentialProject(t *testing.T, binary string, consume, advertise bool) (root, home string) {
	t.Helper()
	root = t.TempDir()
	home = t.TempDir()
	t.Setenv("HOME", home)
	setExecutionCredentialRuntime(t)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("WEFT_LOG_LEVEL", "DEBUG")
	for _, key := range append(plugin.CredentialEnvKeys(), "WEFT_WORKER_CREDENTIAL", "WEFT_DB", "WEFT_API_URL", "WEFT_AUTH_TOKEN_PATH", "WEFT_PROJECT_ROOT") {
		t.Setenv(key, "")
		_ = os.Unsetenv(key)
	}
	dir := filepath.Join(root, ".weft", "plugins", "credential-fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := fmt.Sprintf("name: credential-fixture\nversion: 1.0.0\ntransport: stdio\nbinary: %s\nconsumes_credentials: %v\ncomponents:\n  storage:\n    enabled: true\n  tools:\n    enabled: true\n", binary, consume)
	if advertise {
		manifest = strings.Replace(manifest, "  tools:", "    capabilities:\n      - name: storage:execution-credential-v1\n        category: storage\n        trust: local\n  tools:", 1)
	}
	manifest += "bundle:\n  tools:\n    - name: tasks\n      description: Fixture claim\n      schema_path: claim.json\n"
	mustAuthWrite(t, filepath.Join(dir, "plugin.yaml"), manifest)
	mustAuthWrite(t, filepath.Join(dir, "claim.json"), `{"type":"object","properties":{"action":{"type":"string","enum":["claim"]},"task_id":{"type":"string"},"agent_id":{"type":"string"}},"required":["action","task_id","agent_id"]}`)
	disabled, err := plugin.DiscoverEnabled(root, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, dp := range disabled {
		if dp.Manifest.Name != "credential-fixture" {
			names = append(names, dp.Manifest.Name)
		}
	}
	data, _ := json.Marshal(map[string]any{"plugins_disabled": names})
	mustAuthWrite(t, filepath.Join(root, ".weft", "config.json"), string(data))
	return root, home
}

func mustAuthWrite(t *testing.T, path, body string) {
	t.Helper()
	// Callers supply absolute names in their temporary fixture. Anchor the
	// write in that parent and open only a basename within it.
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		t.Fatal("fixture file path must be absolute")
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	file, err := root.OpenFile(filepath.Base(path), os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := file.WriteString(body)
	closeErr := file.Close()
	if writeErr != nil {
		t.Fatal(writeErr)
	}
	if closeErr != nil {
		t.Fatal(closeErr)
	}
}

func TestExecutionCredentialIntegration(t *testing.T) {
	cliartifact.ParallelProcess(t)
	inputs := captureFixtureInputs()

	isolateExecutionCredentialBuildExplicit(t, &inputs)
	checkout, err := cliartifact.AbsRepositoryPath(".")
	if err != nil {
		t.Fatal(err)
	}
	fixture := buildExecutionCredentialBinaryExplicit(t, inputs, checkout, "./plugins/weft-local/testdata/execution-credential")
	host := buildExecutionCredentialBinaryExplicit(t, inputs, checkout, "./cmd/weft")
	t.Run("unmarked-provider", func(t *testing.T) {
		inputs := inputs.Clone()
		root, _ := executionCredentialDirectoryExplicit(t, &inputs, fixture, true, true)
		assertMarkerFreeAncestry(t, filepath.Dir(root))
		const guidance = "Run `weft init` in the directory that owns the project-local claim or credential provider, or configure an eligible user-installed provider for account-level use."
		for _, args := range [][]string{
			{"tasks", "claim", "--task-id", "scope", "--agent-id", "subject"},
			{"auth", "exec", "--scope-id", "scope", "--subject-id", "subject", "--", fixture, "child-check"},
		} {
			out, stderr, err := runExecutionHostExplicit(t, inputs, host, root, args...)
			if err == nil || out != "" || !strings.Contains(stderr, "NO_PROJECT_STORE") || !strings.Contains(stderr, guidance) {
				t.Errorf("expected project-local %s refusal: %v stdout=%s stderr=%s", args[1], err, out, stderr)
			}
		}
		assertNoScratchStore(t, root)
	})
	t.Run("observed-claim-and-gating", func(t *testing.T) {
		inputs := inputs.Clone()

		for _, consume := range []bool{true, false} {
			for _, mode := range []string{"enforce", "observe"} {
				t.Run(fmt.Sprintf("%v-%s", consume, mode), func(t *testing.T) {
					inputs := inputs.Clone()

					root, home := executionCredentialProjectExplicit(t, &inputs, fixture, consume, true)
					profile := filepath.Join(home, "profile")
					mustAuthWrite(t, profile, "synthetic-profile")
					if err := os.Chmod(profile, 0000); err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = os.Chmod(profile, 0600) })
					inputs = fixtureEnvironment(inputs, "WEFT_AUTH_TOKEN_PATH", profile)
					inputs = fixtureEnvironment(inputs, "WEFT_TASK_TOKEN", executionCredentialCanary)
					inputs = fixtureEnvironment(inputs, "WEFT_PLUGIN_ENV_MODE", mode)
					evidence := filepath.Join(root, "evidence.json")
					inputs = fixtureEnvironment(inputs, "WEFT_TEST_AUTH_EVIDENCE", "evidence.json")
					inputs = fixtureEnvironment(inputs, "WEFT_TEST_AUTH_ARGS", "tasks\nclaim\n--task-id\nscope\n--agent-id\nsubject")
					self, err := cliartifact.CLIExecutable()
					if err != nil {
						t.Fatal(err)
					}
					out, stderr, err := runExecutionHostExplicit(t, inputs, self, root, "-test.run=^TestExecutionCredentialObservedHost$")
					if err != nil {
						t.Fatalf("claim: %v\n%s\n%s", err, out, stderr)
					}
					if !strings.Contains(out, fmt.Sprintf(`"token_present":%v`, consume)) {
						t.Fatalf("wrong token delivery: %s", out)
					}
					data, err := os.ReadFile(evidence)
					if err != nil {
						t.Fatal(err)
					}
					var events []string
					if json.Unmarshal(data, &events) != nil || len(events) == 0 {
						t.Fatal("no host observations")
					}
					for _, event := range events {
						if strings.HasSuffix(event, ":"+profile) {
							t.Fatalf("host opened/probed profile: %s", event)
						}
					}
					if err := os.Chmod(profile, 0600); err != nil {
						t.Fatal(err)
					}
					assertExecutionSecretAbsentExplicit(t, inputs, root, out, stderr)
					assertExecutionSecretAbsentExplicit(t, inputs, home)
				})
			}
		}
	})
	t.Run("request-launch-and-secrecy", func(t *testing.T) {
		inputs := inputs.Clone()

		root, home := executionCredentialProjectExplicit(t, &inputs, fixture, true, true)
		inputs = fixtureEnvironment(inputs, "WEFT_API_TOKEN", "synthetic-operator-token")
		out, stderr, err := runExecutionHostExplicit(t, inputs, host, root, "auth", "exec", "--scope-id", "scope", "--subject-id", "subject", "--", fixture, "child-check")
		if err != nil || out != "child-ok\n" {
			t.Fatalf("launch: %v\n%s\n%s", err, out, stderr)
		}
		assertExecutionSecretAbsentExplicit(t, inputs, root, out, stderr)
		assertExecutionSecretAbsentExplicit(t, inputs, home)
		out, stderr, err = runExecutionHostExplicit(t, inputs, host, root, "auth", "exec", "--scope-id", "scope", "--subject-id", "subject", "--", fixture, "child-exit")
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 23 {
			t.Fatalf("exit not preserved: %v %s %s", err, out, stderr)
		}
	})
	t.Run("refusals-before-store", func(t *testing.T) {
		inputs := inputs.Clone()

		for _, state := range []string{"absent", "incompatible"} {
			t.Run(state, func(t *testing.T) {
				inputs := inputs.Clone()

				root, _ := executionCredentialProjectExplicit(t, &inputs, fixture, true, false)
				dbPath := filepath.Join(root, ".weft", "sdlc.db")
				if state == "incompatible" {
					db, err := sql.Open("sqlite", dbPath)
					if err != nil {
						t.Fatal(err)
					}
					_, err = db.Exec(`CREATE TABLE _weft_meta(key TEXT PRIMARY KEY,value TEXT); INSERT INTO _weft_meta VALUES ('schema_version','9999')`)
					_ = db.Close()
					if err != nil {
						t.Fatal(err)
					}
				}
				before, _ := os.ReadFile(dbPath)
				beforeInfo, _ := os.Stat(dbPath)
				out, stderr, err := runExecutionHostExplicit(t, inputs, host, root, "auth", "exec", "--scope-id", "scope", "--subject-id", "subject", "--", "/bin/false")
				if err == nil || !strings.Contains(stderr, `"code":"CAPABILITY_UNAVAILABLE"`) || !strings.Contains(stderr, "storage:execution-credential-v1") || !strings.Contains(stderr, "Error: CAPABILITY_UNAVAILABLE:") {
					t.Fatalf("refusal: %v %s %s", err, out, stderr)
				}
				after, _ := os.ReadFile(dbPath)
				afterInfo, _ := os.Stat(dbPath)
				if sha256.Sum256(before) != sha256.Sum256(after) || (beforeInfo == nil) != (afterInfo == nil) || (beforeInfo != nil && !beforeInfo.ModTime().Equal(afterInfo.ModTime())) {
					t.Fatal("store changed")
				}
				for _, suffix := range []string{"-wal", "-shm"} {
					if _, err := os.Stat(dbPath + suffix); !os.IsNotExist(err) {
						t.Fatal("store sidecar created")
					}
				}
			})
		}
	})
	t.Run("dispatcher-refusals", func(t *testing.T) {
		inputs := inputs.Clone()

		root, _ := executionCredentialProjectExplicit(t, &inputs, fixture, true, true)
		for _, scope := range []string{"missing-method", "legacy-missing", "resource-missing"} {
			_, stderr, err := runExecutionHostExplicit(t, inputs, host, root, "auth", "exec", "--scope-id", scope, "--subject-id", "subject", "--", "/bin/false")
			code := "CAPABILITY_UNAVAILABLE"
			if scope == "resource-missing" {
				code = "NOT_FOUND"
			}
			if err == nil || !strings.Contains(stderr, `"code":"`+code+`"`) {
				t.Fatalf("real dispatcher refusal %s: %v %s", scope, err, stderr)
			}
		}
	})
	t.Run("local-refusal", func(t *testing.T) {
		inputs := inputs.Clone()

		root, _ := executionCredentialProjectExplicit(t, &inputs, fixture, true, true)
		mustAuthWrite(t, filepath.Join(root, ".weft", "config.json"), `{"plugins_disabled":["credential-fixture"]}`)
		_, stderr, err := runExecutionHostExplicit(t, inputs, host, root, "auth", "exec", "--scope-id", "scope", "--subject-id", "subject", "--", "/bin/false")
		if err == nil || !strings.Contains(stderr, `"code":"CAPABILITY_UNAVAILABLE"`) {
			t.Fatalf("local refusal: %v %s", err, stderr)
		}
		if !strings.Contains(stderr, `"missing_capability":"`+coreplugin.ExecutionCredentialCapability+`"`) {
			t.Fatalf("local refusal lost missing capability identity: %s", stderr)
		}
		if _, err := os.Stat(filepath.Join(root, ".weft", "sdlc.db")); !os.IsNotExist(err) {
			t.Fatal("local refusal created a store")
		}
	})
	t.Run("absence-distinct-from-failure", func(t *testing.T) {
		inputs := inputs.Clone()

		root, _ := executionCredentialProjectExplicit(t, &inputs, fixture, true, true)
		mustAuthWrite(t, filepath.Join(root, ".weft", "config.json"), `{"plugins_disabled":["weft-local","credential-fixture"]}`)
		_, stderr, err := runExecutionHostExplicit(t, inputs, host, root, "auth", "exec", "--scope-id", "scope", "--subject-id", "subject", "--", "/bin/false")
		if err == nil || !strings.Contains(stderr, `"code":"CAPABILITY_UNAVAILABLE"`) {
			t.Fatalf("no-owner refusal %v %s", err, stderr)
		}
		mustAuthWrite(t, filepath.Join(root, ".weft", "config.json"), `{"plugins_disabled":["weft-local"]}`)
		if err := os.Remove(fixture); err != nil {
			t.Fatal(err)
		}
		_, stderr, err = runExecutionHostExplicit(t, inputs, host, root, "auth", "exec", "--scope-id", "scope", "--subject-id", "subject", "--", "/bin/false")
		if err == nil || strings.Contains(stderr, `"code":"CAPABILITY_UNAVAILABLE"`) {
			t.Fatalf("failed provider masked %v %s", err, stderr)
		}
	})
}
