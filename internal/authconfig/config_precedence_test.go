package authconfig

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/internal/plugin"
)

type authConfigKey struct {
	key         string
	manifestKey string
	envKey      string
}

var authConfigKeys = []authConfigKey{
	{
		key:         "auth.api_url",
		manifestKey: "api_url",
		envKey:      "WEFT_API_URL",
	},
	{
		key:         "auth.worker_api_url",
		manifestKey: "worker_api_url",
		envKey:      "WEFT_WORKER_API_URL",
	},
	{
		key:         "auth.web_app_url",
		manifestKey: "web_app_url",
		envKey:      "WEB_APP_URL",
	},
	{
		key:         "auth.token_path",
		manifestKey: "token_path",
		envKey:      "WEFT_AUTH_TOKEN_PATH",
	},
}

func TestBuildPluginConfigSnapshot_ConfigPrecedenceMatrix(t *testing.T) {
	for _, cfgKey := range authConfigKeys {
		t.Run(cfgKey.key, func(t *testing.T) {
			for mask := 0; mask < 16; mask++ {
				mask := mask
				t.Run(fmt.Sprintf("manifest=%t/user=%t/project=%t/env=%t",
					mask&1 != 0,
					mask&2 != 0,
					mask&4 != 0,
					mask&8 != 0,
				), func(t *testing.T) {
					home := t.TempDir()
					projectRoot := t.TempDir()
					t.Setenv("HOME", home)
					clearAuthConfigEnv(t)

					manifestValue := sourceValue(cfgKey.key, "manifest")
					userValue := sourceValue(cfgKey.key, "user")
					projectValue := sourceValue(cfgKey.key, "project")
					envValue := sourceValue(cfgKey.key, "env")

					discovered := []plugin.DiscoveredPlugin{}
					if mask&1 != 0 {
						discovered = []plugin.DiscoveredPlugin{testAuthDiscoveredPlugin(map[string]string{
							cfgKey.manifestKey: manifestValue,
						})}
					}
					if mask&2 != 0 {
						writeAuthConfigMap(t, filepath.Join(home, ".weft", "config.json"), map[string]string{
							cfgKey.key: userValue,
						})
					}
					if mask&4 != 0 {
						writeAuthConfigMap(t, filepath.Join(projectRoot, ".weft", "config.json"), map[string]string{
							cfgKey.key: projectValue,
						})
					}
					if mask&8 != 0 {
						t.Setenv(cfgKey.envKey, envValue)
					}

					snapshot := BuildPluginConfigSnapshot(projectRoot, "", nil, discovered)
					want, wantPresent := expectedPrecedenceValue(mask, manifestValue, userValue, projectValue, envValue)
					if got := snapshot.String(cfgKey.key); got != want {
						t.Fatalf("snapshot.String(%q) = %q, want %q", cfgKey.key, got, want)
					}
					if got := snapshot.Has(cfgKey.key); got != wantPresent {
						t.Fatalf("snapshot.Has(%q) = %t, want %t", cfgKey.key, got, wantPresent)
					}
				})
			}
		})
	}
}

func TestLoad_WorkerAPIURLCascadesFromAPIURLOverride(t *testing.T) {
	tests := []struct {
		name          string
		userConfig    map[string]string
		projectConfig map[string]string
		env           map[string]string
		wantAPIURL    string
		wantWorkerURL string
	}{
		{
			name: "user api only",
			userConfig: map[string]string{
				"auth.api_url": "https://user-api.example.com",
			},
			wantAPIURL:    "https://user-api.example.com",
			wantWorkerURL: "https://user-api.example.com",
		},
		{
			name: "project api only",
			userConfig: map[string]string{
				"auth.api_url": "https://user-api.example.com",
			},
			projectConfig: map[string]string{
				"auth.api_url": "https://project-api.example.com",
			},
			wantAPIURL:    "https://project-api.example.com",
			wantWorkerURL: "https://project-api.example.com",
		},
		{
			name: "env api only",
			userConfig: map[string]string{
				"auth.api_url": "https://user-api.example.com",
			},
			projectConfig: map[string]string{
				"auth.api_url": "https://project-api.example.com",
			},
			env: map[string]string{
				"WEFT_API_URL": "https://env-api.example.com",
			},
			wantAPIURL:    "https://env-api.example.com",
			wantWorkerURL: "https://env-api.example.com",
		},
		{
			name: "user worker beats user api cascade",
			userConfig: map[string]string{
				"auth.api_url":        "https://user-api.example.com",
				"auth.worker_api_url": "https://user-worker.example.com",
			},
			wantAPIURL:    "https://user-api.example.com",
			wantWorkerURL: "https://user-worker.example.com",
		},
		{
			name: "project worker beats user worker",
			userConfig: map[string]string{
				"auth.api_url":        "https://user-api.example.com",
				"auth.worker_api_url": "https://user-worker.example.com",
			},
			projectConfig: map[string]string{
				"auth.worker_api_url": "https://project-worker.example.com",
			},
			wantAPIURL:    "https://user-api.example.com",
			wantWorkerURL: "https://project-worker.example.com",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			projectRoot := t.TempDir()
			t.Setenv("HOME", home)
			clearAuthConfigEnv(t)

			writeProjectAuthManifest(t, projectRoot, map[string]string{
				"api_url":     "https://manifest-api.example.com",
				"web_app_url": "https://manifest-app.example.com",
			})
			if len(tc.userConfig) > 0 {
				writeAuthConfigMap(t, filepath.Join(home, ".weft", "config.json"), tc.userConfig)
			}
			if len(tc.projectConfig) > 0 {
				writeAuthConfigMap(t, filepath.Join(projectRoot, ".weft", "config.json"), tc.projectConfig)
			}
			for key, value := range tc.env {
				t.Setenv(key, value)
			}

			got := Load(projectRoot)
			if got.APIURL != tc.wantAPIURL {
				t.Fatalf("APIURL = %q, want %q", got.APIURL, tc.wantAPIURL)
			}
			if got.WorkerAPIURL != tc.wantWorkerURL {
				t.Fatalf("WorkerAPIURL = %q, want %q", got.WorkerAPIURL, tc.wantWorkerURL)
			}
		})
	}
}

func TestBuildPluginConfigSnapshot_UserExplicitEmptyMasksManifestDefault(t *testing.T) {
	// Empty user strings are explicit values: they mask lower-precedence
	// manifest defaults instead of being treated as absent config.
	for _, cfgKey := range authConfigKeys {
		t.Run(cfgKey.key, func(t *testing.T) {
			home := t.TempDir()
			projectRoot := t.TempDir()
			t.Setenv("HOME", home)
			clearAuthConfigEnv(t)

			writeAuthConfigMap(t, filepath.Join(home, ".weft", "config.json"), map[string]string{
				cfgKey.key: "",
			})
			snapshot := BuildPluginConfigSnapshot(projectRoot, "", nil, []plugin.DiscoveredPlugin{
				testAuthDiscoveredPlugin(map[string]string{
					cfgKey.manifestKey: sourceValue(cfgKey.key, "manifest"),
				}),
			})

			if got := snapshot.String(cfgKey.key); got != "" {
				t.Fatalf("snapshot.String(%q) = %q, want explicit empty", cfgKey.key, got)
			}
			if !snapshot.Has(cfgKey.key) {
				t.Fatalf("snapshot.Has(%q) = false, want true for explicit empty", cfgKey.key)
			}
		})
	}
}

func TestLoad_FreshInstallUsesManifestDefaults(t *testing.T) {
	home := t.TempDir()
	projectRoot := t.TempDir()
	t.Setenv("HOME", home)
	clearAuthConfigEnv(t)

	writeProjectAuthManifest(t, projectRoot, map[string]string{
		"api_url":        "https://manifest-api.example.com",
		"worker_api_url": "https://manifest-worker.example.com",
		"web_app_url":    "https://manifest-app.example.com",
		"token_path":     "/tmp/manifest-token.json",
	})

	got := Load(projectRoot)
	if got.APIURL != "https://manifest-api.example.com" {
		t.Fatalf("APIURL = %q, want manifest default", got.APIURL)
	}
	if got.WorkerAPIURL != "https://manifest-worker.example.com" {
		t.Fatalf("WorkerAPIURL = %q, want manifest default", got.WorkerAPIURL)
	}
	if got.WebAppURL != "https://manifest-app.example.com" {
		t.Fatalf("WebAppURL = %q, want manifest default", got.WebAppURL)
	}
	if got.TokenPath != "/tmp/manifest-token.json" {
		t.Fatalf("TokenPath = %q, want manifest default", got.TokenPath)
	}
}

func expectedPrecedenceValue(mask int, manifest, user, project, env string) (string, bool) {
	switch {
	case mask&8 != 0:
		return env, true
	case mask&4 != 0:
		return project, true
	case mask&2 != 0:
		return user, true
	case mask&1 != 0:
		return manifest, true
	default:
		return "", false
	}
}

func sourceValue(key, source string) string {
	return fmt.Sprintf("https://%s.%s.test", source, configKeyName(key))
}

func configKeyName(key string) string {
	switch key {
	case "auth.api_url":
		return "api"
	case "auth.worker_api_url":
		return "workerapi"
	case "auth.web_app_url":
		return "app"
	case "auth.token_path":
		return "token"
	default:
		return "unknown"
	}
}

func testAuthDiscoveredPlugin(config map[string]string) plugin.DiscoveredPlugin {
	componentConfig := make(map[string]interface{}, len(config))
	for key, value := range config {
		componentConfig[key] = value
	}
	return plugin.DiscoveredPlugin{
		Source: plugin.SourceInstalled,
		Manifest: &plugin.Manifest{
			Name:      "test-auth",
			Transport: "http",
			Endpoint:  "https://manifest-endpoint.example.com",
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"auth": &plugin.Component{
					Enabled: true,
					Config:  componentConfig,
				},
			}),
		},
	}
}

func writeProjectAuthManifest(t *testing.T, projectRoot string, config map[string]string) {
	t.Helper()

	pluginConfig := make(map[string]interface{}, len(config))
	for key, value := range config {
		pluginConfig[key] = value
	}
	manifest := plugin.Manifest{
		Name:      "test-auth",
		Version:   "1.0.0",
		Transport: "http",
		Endpoint:  "https://manifest-endpoint.example.com",
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"auth": &plugin.Component{
				Enabled: true,
				Config:  pluginConfig,
			},
		}),
	}

	data, err := yaml.Marshal(manifest)
	if err != nil {
		t.Fatalf("marshal plugin manifest: %v", err)
	}

	pluginDir := filepath.Join(projectRoot, ".weft", "plugins", "test-auth")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.yaml"), data, 0o644); err != nil {
		t.Fatalf("write plugin manifest: %v", err)
	}
}

func writeAuthConfigMap(t *testing.T, path string, values map[string]string) {
	t.Helper()

	data, err := json.MarshalIndent(values, "", "  ")
	if err != nil {
		t.Fatalf("marshal auth config: %v", err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir config dir: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write auth config: %v", err)
	}
}

func clearAuthConfigEnv(t *testing.T) {
	t.Helper()

	for _, key := range []string{"WEFT_API_URL", "WEFT_WORKER_API_URL", "WEB_APP_URL", "WEFT_AUTH_TOKEN_PATH"} {
		clearEnv(t, key)
	}
}

func clearEnv(t *testing.T, key string) {
	t.Helper()

	oldValue, hadOldValue := os.LookupEnv(key)
	if err := os.Unsetenv(key); err != nil {
		t.Fatalf("unset %s: %v", key, err)
	}
	t.Cleanup(func() {
		if hadOldValue {
			if err := os.Setenv(key, oldValue); err != nil {
				t.Fatalf("restore %s: %v", key, err)
			}
			return
		}
		if err := os.Unsetenv(key); err != nil {
			t.Fatalf("restore unset %s: %v", key, err)
		}
	})
}
