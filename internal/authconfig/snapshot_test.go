package authconfig

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

func TestBuildPluginConfigSnapshot_UsesPluginManifestDefaults(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	discovered := []plugin.DiscoveredPlugin{
		{
			Source: plugin.SourceInstalled,
			Manifest: &plugin.Manifest{
				Name:      "example-cloud",
				Transport: "http",
				Endpoint:  "https://api.wefthq.com",
				Components: plugin.NewComponentMap(map[string]*plugin.Component{
					"auth": &plugin.Component{
						Enabled: true,
						Config: map[string]interface{}{
							"web_app_url":    "https://app.wefthq.com",
							"worker_api_url": "https://worker.wefthq.com",
						},
					},
				}),
			},
		},
	}

	snapshot := BuildPluginConfigSnapshot("/project", "", nil, discovered)
	if got := snapshot.String("auth.api_url"); got != "https://api.wefthq.com" {
		t.Fatalf("snapshot auth.api_url = %q, want %q", got, "https://api.wefthq.com")
	}
	if got := snapshot.String("auth.web_app_url"); got != "https://app.wefthq.com" {
		t.Fatalf("snapshot auth.web_app_url = %q, want %q", got, "https://app.wefthq.com")
	}
	if got := snapshot.String("auth.worker_api_url"); got != "https://worker.wefthq.com" {
		t.Fatalf("snapshot auth.worker_api_url = %q, want %q", got, "https://worker.wefthq.com")
	}
}

func TestBuildPluginConfigSnapshot_DoesNotCarryDesignEnforcement(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	// Contract: design enforcement is an SDLC-plugin policy, not a host config
	// key. The host must not fabricate or forward a design.enforcement_enabled
	// value into the plugin ConfigSnapshot (core purity forbids core owning it,
	// and there is no operator-settable source for it). The plugin defaults
	// enforcement ON on its own; process definitions are the supported control.
	snapshot := BuildPluginConfigSnapshot("/project", "", nil, nil)
	if snapshot.Has("design.enforcement_enabled") {
		t.Fatalf("snapshot must not carry design.enforcement_enabled; got %q", snapshot.String("design.enforcement_enabled"))
	}
}

func TestBuildPluginConfigSnapshot_PrefersEnvAndConfigOverrides(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_URL", "https://env.example.com")
	t.Setenv("WEB_APP_URL", "https://env-app.example.com")

	projectRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(projectRoot, ".weft"), 0o755); err != nil {
		t.Fatalf("mkdir project config dir: %v", err)
	}
	configJSON := []byte("{\n  \"auth.api_url\": \"https://project.example.com\",\n  \"auth.worker_api_url\": \"https://project-worker.example.com\"\n}\n")
	if err := os.WriteFile(filepath.Join(projectRoot, ".weft", "config.json"), configJSON, 0o644); err != nil {
		t.Fatalf("write project config: %v", err)
	}

	discovered := []plugin.DiscoveredPlugin{
		{
			Source: plugin.SourceInstalled,
			Manifest: &plugin.Manifest{
				Name:      "example-cloud",
				Transport: "http",
				Endpoint:  "https://api.wefthq.com",
				Components: plugin.NewComponentMap(map[string]*plugin.Component{
					"auth": &plugin.Component{
						Enabled: true,
						Config: map[string]interface{}{
							"web_app_url":    "https://app.wefthq.com",
							"worker_api_url": "https://worker.wefthq.com",
						},
					},
				}),
			},
		},
	}

	snapshot := BuildPluginConfigSnapshot(projectRoot, "", nil, discovered)
	if got := snapshot.String("auth.api_url"); got != "https://env.example.com" {
		t.Fatalf("snapshot auth.api_url = %q, want %q", got, "https://env.example.com")
	}
	if got := snapshot.String("auth.web_app_url"); got != "https://env-app.example.com" {
		t.Fatalf("snapshot auth.web_app_url = %q, want %q", got, "https://env-app.example.com")
	}
	if got := snapshot.String("auth.worker_api_url"); got != "https://project-worker.example.com" {
		t.Fatalf("snapshot auth.worker_api_url = %q, want %q", got, "https://project-worker.example.com")
	}
}

func TestBuildPluginConfigSnapshot_DoesNotDeriveWorkerAPIFromAPIURL(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeUserAuthConfig(t, home, "{\n  \"auth.api_url\": \"https://dev\"\n}\n")

	discovered := []plugin.DiscoveredPlugin{
		{
			Source: plugin.SourceInstalled,
			Manifest: &plugin.Manifest{
				Name:      "example-cloud",
				Transport: "http",
				Endpoint:  "https://prod",
				Components: plugin.NewComponentMap(map[string]*plugin.Component{
					"auth": &plugin.Component{
						Enabled: true,
						Config: map[string]interface{}{
							"api_url":     "https://prod",
							"web_app_url": "https://app",
						},
					},
				}),
			},
		},
	}

	snapshot := BuildPluginConfigSnapshot("/project", "", nil, discovered)
	if got := snapshot.String("auth.api_url"); got != "https://dev" {
		t.Fatalf("snapshot auth.api_url = %q, want %q", got, "https://dev")
	}
	if got := snapshot.String("auth.worker_api_url"); got != "" {
		t.Fatalf("snapshot auth.worker_api_url = %q, want empty so Load can fall back after overrides", got)
	}
}
