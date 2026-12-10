package authconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoad_UsesProjectAndEnvOverrides(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_URL", "https://env-api.example.com")
	t.Setenv("WEB_APP_URL", "https://env-app.example.com")

	projectRoot := t.TempDir()
	configDir := filepath.Join(projectRoot, ".weft")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	configJSON := []byte("{\n" +
		"  \"auth.api_url\": \"https://project-api.example.com\",\n" +
		"  \"auth.worker_api_url\": \"https://project-worker.example.com\",\n" +
		"  \"auth.token_path\": \"/tmp/project-session.json\"\n" +
		"}\n")
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), configJSON, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got := Load(projectRoot)
	if got.APIURL != "https://env-api.example.com" {
		t.Fatalf("APIURL = %q, want %q", got.APIURL, "https://env-api.example.com")
	}
	if got.WebAppURL != "https://env-app.example.com" {
		t.Fatalf("WebAppURL = %q, want %q", got.WebAppURL, "https://env-app.example.com")
	}
	if got.WorkerAPIURL != "https://project-worker.example.com" {
		t.Fatalf("WorkerAPIURL = %q, want %q", got.WorkerAPIURL, "https://project-worker.example.com")
	}
	if got.TokenPath != "/tmp/project-session.json" {
		t.Fatalf("TokenPath = %q, want %q", got.TokenPath, "/tmp/project-session.json")
	}
}

func TestLoad_FallsBackWorkerAPIToAPIURL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	projectRoot := t.TempDir()
	configDir := filepath.Join(projectRoot, ".weft")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	configJSON := []byte("{\n  \"auth.api_url\": \"https://project-api.example.com\"\n}\n")
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), configJSON, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	got := Load(projectRoot)
	if got.APIURL != "https://project-api.example.com" {
		t.Fatalf("APIURL = %q, want %q", got.APIURL, "https://project-api.example.com")
	}
	if got.WorkerAPIURL != got.APIURL {
		t.Fatalf("WorkerAPIURL = %q, want fallback to APIURL %q", got.WorkerAPIURL, got.APIURL)
	}
}

func TestLoad_UserAPIOverridePropagatesToWorkerAPIWhenManifestOmitsWorkerAPI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeUserAuthConfig(t, home, "{\n  \"auth.api_url\": \"https://dev\"\n}\n")

	projectRoot := t.TempDir()
	writeAuthPluginManifest(t, projectRoot, `name: cloud-auth
version: 1.0.0
transport: http
endpoint: https://prod
components:
  auth:
    enabled: true
    config:
      api_url: "https://prod"
      web_app_url: "https://app"
`)

	got := Load(projectRoot)
	if got.APIURL != "https://dev" {
		t.Fatalf("APIURL = %q, want %q", got.APIURL, "https://dev")
	}
	if got.WorkerAPIURL != "https://dev" {
		t.Fatalf("WorkerAPIURL = %q, want user APIURL fallback %q", got.WorkerAPIURL, "https://dev")
	}
}

func TestLoad_PreservesExplicitManifestWorkerAPIWhenUserOverridesAPI(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeUserAuthConfig(t, home, "{\n  \"auth.api_url\": \"https://dev\"\n}\n")

	projectRoot := t.TempDir()
	writeAuthPluginManifest(t, projectRoot, `name: split-host-auth
version: 1.0.0
transport: http
endpoint: https://prod
components:
  auth:
    enabled: true
    config:
      api_url: "https://prod"
      worker_api_url: "https://worker"
      web_app_url: "https://app"
`)

	got := Load(projectRoot)
	if got.APIURL != "https://dev" {
		t.Fatalf("APIURL = %q, want %q", got.APIURL, "https://dev")
	}
	if got.WorkerAPIURL != "https://worker" {
		t.Fatalf("WorkerAPIURL = %q, want explicit manifest worker API %q", got.WorkerAPIURL, "https://worker")
	}
}

func TestAuthWorkerAPIBaseURL_UserAPIOverridePropagatesWhenNoWorkerAPIConfigured(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeUserAuthConfig(t, home, "{\n  \"auth.api_url\": \"https://dev\"\n}\n")

	projectRoot := t.TempDir()
	writeAuthPluginManifest(t, projectRoot, `name: worker-auth
version: 1.0.0
transport: http
endpoint: https://prod
components:
  auth:
    enabled: true
    config:
      api_url: "https://prod"
      web_app_url: "https://app"
`)

	if got := AuthWorkerAPIBaseURL(projectRoot); got != "https://dev" {
		t.Fatalf("AuthWorkerAPIBaseURL() = %q, want user APIURL fallback %q", got, "https://dev")
	}
}

func TestAuthRuntimeConfig_ExportedHelpers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_URL", "https://env-api.example.com")
	t.Setenv("WEFT_WORKER_API_URL", "https://env-worker.example.com")

	projectRoot := t.TempDir()
	if got := AuthAPIURL(projectRoot); got != "https://env-api.example.com" {
		t.Fatalf("AuthAPIURL() = %q, want %q", got, "https://env-api.example.com")
	}
	if got := AuthWorkerAPIBaseURL(projectRoot); got != "https://env-worker.example.com" {
		t.Fatalf("AuthWorkerAPIBaseURL() = %q, want %q", got, "https://env-worker.example.com")
	}
}

func writeUserAuthConfig(t *testing.T, home, configJSON string) {
	t.Helper()

	configDir := filepath.Join(home, ".weft")
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatalf("MkdirAll user config dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte(configJSON), 0o644); err != nil {
		t.Fatalf("WriteFile user config: %v", err)
	}
}

func writeAuthPluginManifest(t *testing.T, projectRoot, manifest string) {
	t.Helper()

	pluginDir := filepath.Join(projectRoot, ".weft", "plugins", "auth")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("MkdirAll plugin dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("WriteFile plugin manifest: %v", err)
	}
}
