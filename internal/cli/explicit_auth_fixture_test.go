package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/plugin"
)

func setExecutionCredentialRuntimeExplicit(t *testing.T, inputs *fixtureInputs) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0700); err != nil {
		t.Fatal(err)
	}
	*inputs = fixtureEnvironment(*inputs, "WEFT_RUNTIME_DIR", directory)
}

func executionCredentialProjectExplicit(t *testing.T, inputs *fixtureInputs, binary string, consume, advertise bool) (root, home string) {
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
