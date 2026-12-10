package authconfig

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDaemonDependencyResolutionCharacterization_AuthDisabledDefaults(t *testing.T) {
	for _, key := range []string{"HOME", "WEFT_HOME", "WEFT_RUNTIME_DIR", "WEFT_BUNDLED_PLUGIN_CACHE", "TMPDIR"} {
		dir := t.TempDir()
		if err := os.Chmod(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(dir, ".weft"), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv(key, dir)
	}
	clearAuthConfigEnv(t)
	t.Setenv("WEFT_DB", "")
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)
	tokenPath := filepath.Join(root, "unused-token.json")
	writeProjectAuthManifest(t, root, map[string]string{"api_url": "https://fixture.invalid/api", "web_app_url": "https://fixture.invalid/web", "token_path": tokenPath})
	configPath := filepath.Join(root, ".weft", "config.json")
	writeConfig := func(disabled bool, overrides map[string]string) {
		t.Helper()
		values := map[string]any{}
		if disabled {
			values["plugins_disabled"] = []string{"test-auth"}
		} else {
			values["plugins_disabled"] = []string{}
		}
		for key, value := range overrides {
			values[key] = value
		}
		data, err := json.Marshal(values)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(configPath, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	want := RuntimeConfig{APIURL: "https://fixture.invalid/api", WebAppURL: "https://fixture.invalid/web", TokenPath: tokenPath, WorkerAPIURL: "https://fixture.invalid/api"}
	for _, disabled := range []bool{true, false} {
		writeConfig(disabled, nil)
		expected := want
		if disabled {
			expected = RuntimeConfig{}
		}
		if got := Load(root); got != expected {
			t.Fatalf("disabled=%t: Load=%+v want=%+v", disabled, got, expected)
		}
	}
	writeConfig(true, nil)
	writeAuthConfigMap(t, filepath.Join(os.Getenv("HOME"), ".weft", "config.json"), map[string]string{"auth.api_url": "https://user.invalid/api"})
	if got := Load(root); got.APIURL != "https://user.invalid/api" || got.WorkerAPIURL != got.APIURL {
		t.Fatalf("user override=%+v", got)
	}
	writeConfig(true, map[string]string{"auth.api_url": "https://project.invalid/api"})
	if got := Load(root); got.APIURL != "https://project.invalid/api" || got.WorkerAPIURL != got.APIURL {
		t.Fatalf("project override=%+v", got)
	}
	t.Setenv("WEFT_API_URL", "https://env.invalid/api")
	if got := Load(root); got.APIURL != "https://env.invalid/api" || got.WorkerAPIURL != got.APIURL {
		t.Fatalf("env override=%+v", got)
	}
	if _, err := os.Stat(tokenPath); !os.IsNotExist(err) {
		t.Fatalf("Load touched token storage: %v", err)
	}
}
