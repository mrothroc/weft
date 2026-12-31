package app

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/workspacebinding"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/internal/authconfig"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
)

type appPluginMockTransport struct{}

func (m *appPluginMockTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	result, _ := json.Marshal(map[string]string{"component": req.Component})
	return &plugin.Response{Type: plugin.TypeResponse, Result: result, RequestID: req.RequestID}, nil
}

func (m *appPluginMockTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (m *appPluginMockTransport) Close() error { return nil }

func TestAttachPluginEnv_IncludesConfigSnapshot(t *testing.T) {
	t.Setenv("WEFT_PLUGIN_ENV_MODE", "enforce")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_URL", "https://api.example.com")
	t.Setenv("WEFT_API_TOKEN", "test-token")

	discovered := []plugin.DiscoveredPlugin{
		{
			// ConsumesCredentials gates credential passthrough; example-cloud
			// declares it in its plugin.json, so the test mock does too.
			Manifest: &plugin.Manifest{Name: "example-cloud", ConsumesCredentials: true},
			Source:   plugin.SourceUser,
		},
	}
	cfg := &config.Config{
		Process:         "software-engineering",
		ReviewRoots:     []string{"/repo", "/shared"},
		PluginsDisabled: []string{"legacy"},
	}
	envSnapshot := authconfig.BuildPluginConfigSnapshot("/project", "https://api.example.com", cfg, nil)

	got, attachErr := plugin.AttachPluginEnvironment(discovered, "/project/.weft/weft.db", "/project", envSnapshot)
	if attachErr != nil {
		t.Fatal(attachErr)
	}
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	env := got[0].Env
	if env["WEFT_PROJECT_ROOT"] != "/project" {
		t.Fatalf("WEFT_PROJECT_ROOT = %q, want %q", env["WEFT_PROJECT_ROOT"], "/project")
	}
	if env["WEFT_DB"] != "/project/.weft/weft.db" {
		t.Fatalf("WEFT_DB = %q, want %q", env["WEFT_DB"], "/project/.weft/weft.db")
	}
	if env["WEFT_PLUGIN_CONFIG"] == "" {
		t.Fatal("WEFT_PLUGIN_CONFIG was not set")
	}
	// Phase 5: legacy per-key env vars are no longer forwarded. Plugins read
	// these values from the snapshot inside WEFT_PLUGIN_CONFIG instead.
	if v, leaked := env["WEFT_API_URL"]; leaked {
		t.Errorf("WEFT_API_URL should not be forwarded; got %q", v)
	}
	if v, leaked := env["WEFT_REVIEW_ROOTS"]; leaked {
		t.Errorf("WEFT_REVIEW_ROOTS should not be forwarded; got %q", v)
	}
	if env["WEFT_API_TOKEN"] != "test-token" {
		t.Errorf("WEFT_API_TOKEN = %q, want test-token", env["WEFT_API_TOKEN"])
	}
	for _, key := range plugin.CredentialEnvKeys() {
		if slices.Contains(got[0].BlockedEnv, key) {
			t.Errorf("plugin declaring consumes_credentials must not block credential keys; got BlockedEnv=%v", got[0].BlockedEnv)
		}
	}

	var snapshot coreplugin.ConfigSnapshot
	if err := json.Unmarshal([]byte(env["WEFT_PLUGIN_CONFIG"]), &snapshot); err != nil {
		t.Fatalf("unmarshal WEFT_PLUGIN_CONFIG: %v", err)
	}
	if !snapshot.Has("auth.api_url") {
		t.Fatal("snapshot missing auth.api_url")
	}
	if snapshot.String("auth.api_url") != "https://api.example.com" {
		t.Errorf("snapshot auth.api_url = %q", snapshot.String("auth.api_url"))
	}
	if snapshot.String("process") != "software-engineering" {
		t.Errorf("snapshot process = %q", snapshot.String("process"))
	}
	// Deployment mode is retired: the snapshot must not carry a "mode" key.
	if snapshot.Has("mode") {
		t.Errorf("snapshot unexpectedly carries a mode key = %q", snapshot.String("mode"))
	}
	if roots := snapshot.StringSlice("review_roots"); !reflect.DeepEqual(roots, []string{"/repo", "/shared"}) {
		t.Errorf("snapshot review_roots = %#v", roots)
	}
	if disabled := snapshot.StringSlice("plugins_disabled"); !reflect.DeepEqual(disabled, []string{"legacy"}) {
		t.Errorf("snapshot plugins_disabled = %#v", disabled)
	}
}

// TestAttachPluginEnv_WithoutConsumesCredentials_BlocksCredentialEnv asserts
// that a plugin whose manifest does not declare consumes_credentials never
// receives operator credential env vars in its Env map and additionally has
// those keys recorded in BlockedEnv so the stdio loader strips them from the
// inherited parent environment. This is the least-privilege guarantee.
func TestAttachPluginEnv_WithoutConsumesCredentials_BlocksCredentialEnv(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_TOKEN", "operator-token")
	t.Setenv("WEFT_AUTH_TOKEN", "operator-auth")
	t.Setenv("WEFT_REFRESH_TOKEN", "operator-refresh")
	t.Setenv("WEFT_API_KEY", "operator-key")
	t.Setenv("WEFT_TENANT_ID", "operator-tenant")

	discovered := []plugin.DiscoveredPlugin{
		{
			Manifest: &plugin.Manifest{Name: "weft-local"}, // no ConsumesCredentials
			Source:   plugin.SourceEmbedded,
		},
	}
	cfg := &config.Config{Process: "software-engineering"}
	envSnapshot := authconfig.BuildPluginConfigSnapshot("/project", "https://api.example.com", cfg, nil)

	got, attachErr := plugin.AttachPluginEnvironment(discovered, "/project/.weft/weft.db", "/project", envSnapshot)
	if attachErr != nil {
		t.Fatal(attachErr)
	}
	if len(got) != 1 {
		t.Fatalf("len(got) = %d, want 1", len(got))
	}
	env := got[0].Env

	// Common env must still be present.
	if env["WEFT_PROJECT_ROOT"] != "/project" {
		t.Errorf("WEFT_PROJECT_ROOT = %q, want %q", env["WEFT_PROJECT_ROOT"], "/project")
	}
	if env["WEFT_DB"] != "/project/.weft/weft.db" {
		t.Errorf("WEFT_DB = %q, want %q", env["WEFT_DB"], "/project/.weft/weft.db")
	}
	if env["WEFT_PLUGIN_CONFIG"] == "" {
		t.Error("WEFT_PLUGIN_CONFIG must be set even for non-consuming plugins")
	}

	// No credential vars must be in the per-plugin env.
	for _, key := range []string{"WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_REFRESH_TOKEN", "WEFT_API_KEY", "WEFT_TENANT_ID"} {
		if v, present := env[key]; present {
			t.Errorf("plugin without consumes_credentials must not receive %s in Env; got %q", key, v)
		}
	}

	// All credential keys must be recorded in BlockedEnv so the stdio
	// transport strips them from the inherited parent environment.
	blocked := make(map[string]bool, len(got[0].BlockedEnv))
	for _, k := range got[0].BlockedEnv {
		blocked[k] = true
	}
	for _, key := range []string{"WEFT_API_TOKEN", "WEFT_AUTH_TOKEN", "WEFT_REFRESH_TOKEN", "WEFT_API_KEY", "WEFT_TENANT_ID"} {
		if !blocked[key] {
			t.Errorf("BlockedEnv missing %s; got %v", key, got[0].BlockedEnv)
		}
	}
}

// TestAttachPluginEnv_MixedDeclarations exercises the multi-plugin path: one
// plugin declares consumes_credentials, the other does not. They must not
// affect each other's env or BlockedEnv.
func TestAttachPluginEnv_MixedDeclarations(t *testing.T) {
	t.Setenv("WEFT_PLUGIN_ENV_MODE", "enforce")
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_API_TOKEN", "operator-token")

	discovered := []plugin.DiscoveredPlugin{
		{
			Manifest: &plugin.Manifest{Name: "weft-local"},
			Source:   plugin.SourceEmbedded,
		},
		{
			Manifest: &plugin.Manifest{Name: "example-cloud", ConsumesCredentials: true},
			Source:   plugin.SourceUser,
		},
	}
	cfg := &config.Config{Process: "software-engineering"}
	envSnapshot := authconfig.BuildPluginConfigSnapshot("/project", "https://api.example.com", cfg, nil)

	got, attachErr := plugin.AttachPluginEnvironment(discovered, "/project/.weft/weft.db", "/project", envSnapshot)
	if attachErr != nil {
		t.Fatal(attachErr)
	}
	if len(got) != 2 {
		t.Fatalf("len(got) = %d, want 2", len(got))
	}
	if _, present := got[0].Env["WEFT_API_TOKEN"]; present {
		t.Error("weft-local must not receive WEFT_API_TOKEN")
	}
	if len(got[0].BlockedEnv) == 0 {
		t.Error("weft-local must have credential keys in BlockedEnv")
	}
	for _, key := range []string{"USER", "LOGNAME"} {
		if !slices.Contains(got[0].BlockedEnv, key) {
			t.Errorf("BlockedEnv missing %s; got %v", key, got[0].BlockedEnv)
		}
	}
	if got[1].Env["WEFT_API_TOKEN"] != "operator-token" {
		t.Errorf("example-cloud WEFT_API_TOKEN = %q, want operator-token", got[1].Env["WEFT_API_TOKEN"])
	}
	for _, key := range plugin.CredentialEnvKeys() {
		if slices.Contains(got[1].BlockedEnv, key) {
			t.Errorf("example-cloud must not block credential keys; got %v", got[1].BlockedEnv)
		}
	}
}

func TestAppWorkspaceAttachError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	root := t.TempDir()
	t.Chdir(root)
	path := filepath.Join(os.Getenv("HOME"), ".weft", "workspace-bindings.json")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil { // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("corrupt"), 0600); err != nil { // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
		t.Fatal(err)
	}
	result := initPlugins(t.Context(), filepath.Join(root, "sdlc.db"), root, &config.Config{}, "", nil, nil)
	cleanupPluginResult(t, result)
	if result.bootErr == nil || !strings.Contains(result.bootErr.Error(), "bindings") {
		t.Fatalf("want binding bootErr, got %v", result.bootErr)
	}
}

// Isolate the process-wide persistence flag; the protocol child reports the
// value it actually inherited, rather than inspecting an intermediate map.
func TestAppWorkspaceEnvironment(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"cli", "persistent"} {
		t.Run(mode, func(t *testing.T) {
			cmd := exec.Command(binary, "-test.run=^TestAppWorkspaceHostChild$", "--", mode)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", mode, err, out)
			}
		})
	}
}
func TestAppWorkspaceHostChild(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	mode := os.Args[len(os.Args)-1]
	if mode == "persistent" {
		plugin.DeclareHostPersistent()
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_WORKSPACE", "evil")
	root, cwd := t.TempDir(), t.TempDir()
	t.Chdir(cwd)
	if err := workspacebinding.Save(&workspacebinding.Bindings{Bindings: []workspacebinding.Binding{{Name: "root-name", Path: root}, {Name: "cwd-name", Path: cwd}}}); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, ".weft", "plugins", "workspace-fixture")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "env.json")
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "run")
	body := "#!/bin/sh\nexec " + strconv.Quote(binary) + " -test.run=^TestAppWorkspaceProtocolChild$ -- " + strconv.Quote(out) + "\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	manifest := "name: workspace-fixture\nversion: 1.0.0\ntransport: stdio\nbinary: " + script + "\ncomponents:\n  storage:\n    enabled: true\n"
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	result := initPlugins(t.Context(), filepath.Join(root, "sdlc.db"), root, &config.Config{}, "", nil, nil)
	cleanupPluginResult(t, result)
	if result.bootErr != nil {
		t.Fatal(result.bootErr)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := "cwd-name"
	if mode == "persistent" {
		want = "root-name"
	}
	if string(data) != "present:"+want {
		t.Fatalf("child env=%q want %q", data, want)
	}
}
func TestAppWorkspaceProtocolChild(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "--" {
		return
	}
	name, present := os.LookupEnv("WEFT_WORKSPACE")
	value := "absent"
	if present {
		value = "present:" + name
	}
	if err := os.WriteFile(os.Args[len(os.Args)-1], []byte(value), 0600); err != nil { // #nosec G703 -- Path is supplied by this test parent from t.TempDir, not an external caller.
		os.Exit(2)
	}
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	if _, err := reader.ReadFrame(); err != nil {
		os.Exit(3)
	}
	if err := writer.WriteFrame(transport.InitResponse{Type: transport.TypeInitResponse, Name: "workspace-fixture", Version: "1.0.0", ProtocolVersion: transport.ProtocolVersion, Components: []string{"storage"}}); err != nil {
		os.Exit(4)
	}
	for {
		b, err := reader.ReadFrame()
		if err != nil {
			break
		}
		var req plugin.Request
		if json.Unmarshal(b, &req) != nil {
			os.Exit(5)
		}
		if req.Type == "shutdown" {
			break
		}
		if err := writer.WriteFrame(plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: json.RawMessage(`{}`)}); err != nil {
			break
		}
	}
	os.Exit(0)
}
