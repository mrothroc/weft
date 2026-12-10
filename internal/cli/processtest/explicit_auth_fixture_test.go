package processtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/gotestenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func setExecutionCredentialRuntimeExplicit(t *testing.T, inputs *fixtureInputs) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	*inputs = fixtureEnvironment(*inputs, "WEFT_RUNTIME_DIR", directory)
}

func isolateExecutionCredentialBuildExplicit(t *testing.T, inputs *fixtureInputs) {
	t.Helper()
	for _, key := range []string{"GOMODCACHE", "GOCACHE"} {
		command := cliartifact.OwnedGoCommand(t, nil, "env", key)
		command.Env = gotestenv.NoTelemetry(t, inputs.Environ(), "")
		value, err := cliartifact.RunFixtureGoOutput(command)
		if err != nil {
			t.Fatal(err)
		}
		*inputs = fixtureEnvironment(*inputs, key, strings.TrimSpace(string(value)))
	}
	*inputs = fixtureEnvironment(*inputs, "HOME", t.TempDir())
	setExecutionCredentialRuntimeExplicit(t, inputs)
}

func buildExecutionCredentialBinaryExplicit(t *testing.T, inputs fixtureInputs, root, target string) string {
	t.Helper()
	if root != cliartifact.RepositoryPath(".") {
		t.Fatalf("unexpected fixture build root: %s", root)
	}
	compiler := fixtureInputs{Inputs: runtimepath.Inputs{Environment: cliartifact.CompilerEnvironment()}}
	for _, key := range []string{"GOCACHE", "GOMODCACHE", "GOFLAGS", "GOTOOLCHAIN"} {
		if value := inputs.Getenv(key); value != "" {
			compiler = fixtureEnvironment(compiler, key, value)
		}
	}
	source, err := cliartifact.BuildArtifactEnvironment(t.Context(), target, []string{"build"}, nil, nil, compiler.Environ())
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	name := "fixture" + filepath.Ext(source)
	binary := filepath.Join(directory, name)
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	state, err := os.OpenRoot(directory)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	if err := state.WriteFile(name, raw, 0700); err != nil {
		t.Fatal(err)
	}
	return binary
}

func executionCredentialProjectExplicit(t *testing.T, inputs *fixtureInputs, binary string, consume, advertise bool) (root, home string) {
	t.Helper()
	root, home = executionCredentialDirectoryExplicit(t, inputs, binary, consume, advertise)
	mustAuthWrite(t, filepath.Join(root, ".weft", "project-root"), "")
	return root, home
}

func executionCredentialDirectoryExplicit(t *testing.T, inputs *fixtureInputs, binary string, consume, advertise bool) (root, home string) {
	t.Helper()
	root = t.TempDir()
	home = t.TempDir()
	*inputs = fixtureEnvironment(*inputs, "HOME", home)
	setExecutionCredentialRuntimeExplicit(t, inputs)
	*inputs = fixtureEnvironment(*inputs, "WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	*inputs = fixtureEnvironment(*inputs, "TMPDIR", t.TempDir())
	*inputs = fixtureEnvironment(*inputs, "WEFT_LOG_LEVEL", "DEBUG")
	for _, key := range append(plugin.CredentialEnvKeys(), "WEFT_WORKER_CREDENTIAL", "WEFT_DB", "WEFT_API_URL", "WEFT_AUTH_TOKEN_PATH", "WEFT_PROJECT_ROOT") {
		*inputs = fixtureEnvironment(*inputs, key, "")
		_ = func() error { *inputs = inputs.WithEnv(key, nil); return nil }()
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
	names := executionDiscoveryNames(t, *inputs, root)
	data, _ := json.Marshal(map[string]any{"plugins_disabled": names})
	mustAuthWrite(t, filepath.Join(root, ".weft", "config.json"), string(data))
	return root, home
}

func runExecutionHostExplicit(t *testing.T, inputs fixtureInputs, binary, root string, args ...string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, binary, args...)
	command.Dir = root
	command.Env = inputs.Environ()
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	err := command.Run()
	return stdout.String(), stderr.String(), err
}

func assertExecutionSecretAbsentExplicit(t *testing.T, inputs fixtureInputs, root string, outputs ...string) {
	t.Helper()
	assertExecutionSecretAbsentWithLookup(t, inputs.Getenv, root, outputs...)
}

func runBoundaryHostExplicit(t *testing.T, inputs fixtureInputs, binary, root string, args ...string) (string, string, string, error) {
	t.Helper()
	return runBoundaryHostEnvironment(t, inputs.Environ, binary, root, args...)
}

func assertExecutionSecretAbsentWithLookup(t *testing.T, lookup func(string) string, root string, outputs ...string) {
	t.Helper()
	secrets := []string{executionCredentialCanary}
	for _, key := range append(plugin.CredentialEnvKeys(), "WEFT_WORKER_CREDENTIAL") {
		if value := lookup(key); value != "" {
			secrets = append(secrets, value)
		}
	}
	containsSecret := func(data []byte) bool {
		for _, secret := range secrets {
			if bytes.Contains(data, []byte(secret)) {
				return true
			}
		}
		return false
	}
	for _, out := range outputs {
		if containsSecret([]byte(out)) {
			t.Fatal("token in captured output")
		}
	}
	roots := []string{root}
	for _, key := range []string{"HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "TMPDIR"} {
		if directory := lookup(key); directory != "" {
			roots = append(roots, directory)
		}
	}
	seen := map[string]bool{}
	for _, directory := range roots {
		directory = filepath.Clean(directory)
		if seen[directory] {
			continue
		}
		seen[directory] = true
		state, err := os.OpenRoot(directory)
		if err != nil {
			t.Fatal(err)
		}
		err = fs.WalkDir(state.FS(), ".", func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if containsSecret([]byte(path)) {
				t.Error("token persisted in a state path")
			}
			if d.IsDir() {
				return nil
			}
			file, err := state.Open(path)
			if err != nil {
				return err
			}
			data, readErr := io.ReadAll(file)
			closeErr := file.Close()
			if readErr != nil {
				return readErr
			}
			if closeErr != nil {
				return closeErr
			}
			if containsSecret(data) {
				t.Error("token persisted in state file")
			}
			return nil
		})
		closeErr := state.Close()
		if err != nil {
			t.Fatal(err)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}
	}
}

func runBoundaryHostEnvironment(t *testing.T, environment func() []string, binary, root string, args ...string) (string, string, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	state, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = state.Close() }()
	log, err := state.OpenFile("host.log", os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0600)
	if err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(ctx, binary, args...)
	command.Dir = root
	command.Env = environment()
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = io.MultiWriter(&stderr, log)
	result := command.Run()
	if err := log.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, "host.log"))
	if err != nil {
		t.Fatal(err)
	}
	return stdout.String(), stderr.String(), string(data), result
}
