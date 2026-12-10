package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/config"

	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

func TestBuildWorkerBackend_OperatorCloudCapabilityUsesPluginCredentialBackend(t *testing.T) {
	pm := newWorkerBackendPluginManager(t, plugin.SourceUser, "stdio", []plugin.CapabilityDecl{
		{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
	})
	capReg := capability.New()
	capReg.Register(capability.Capability{Name: "daemon:worker-operator", Category: capability.Worker, Trust: capability.TrustCloud, Source: "remote-worker"})

	selection := testWorkerCredentialSelection("worker-remote")
	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		canonicalTempDir(t),
		"https://api.example.invalid",
		true,
		testWorkerIdentity(t),
		pm,
		capReg,
		selection,
		false,
	)
	if err != nil {
		t.Fatalf("buildWorkerBackend: %v", err)
	}
	if scopeID != "" {
		t.Fatalf("scopeID = %q, want empty for plugin-owned tenancy", scopeID)
	}
	if _, ok := leaser.(*pluginWorkerCredentialBackend); !ok {
		t.Fatalf("leaser = %T, want *pluginWorkerCredentialBackend", leaser)
	}
	if _, ok := reporter.(*pluginWorkerCredentialBackend); !ok {
		t.Fatalf("reporter = %T, want *pluginWorkerCredentialBackend", reporter)
	}
	pr, ok := lifecycle.(*preRegisteredLifecycle)
	if !ok {
		t.Fatalf("lifecycle = %T, want *preRegisteredLifecycle for selected WorkerID", lifecycle)
	}
	if _, ok := pr.inner.(*pluginWorkerCredentialBackend); !ok {
		t.Fatalf("preRegisteredLifecycle.inner = %T, want *pluginWorkerCredentialBackend", pr.inner)
	}
	if pr.workerID != "worker-remote" {
		t.Fatalf("preRegisteredLifecycle.workerID = %q, want worker-remote", pr.workerID)
	}
}

// TestBuildWorkerBackend_LegacyWorkerCapabilityNamesNoLongerRecognized proves the
// migration removed the legacy worker:c2/worker:remote credential-trust trigger. A
// daemon manifest that declares ONLY the retired names (cloud trust) — even under an
// explicit WEFT_WORKER_CREDENTIAL intent — is NOT a trusted remote-worker provider
// (isRemoteWorkerCapabilityDecl now matches only daemon:worker-operator), so the
// backend fails closed rather than selecting the cloud credential backend. This is
// the regression guard against re-introducing dual recognition.
func TestBuildWorkerBackend_LegacyWorkerCapabilityNamesNoLongerRecognized(t *testing.T) {
	pm := newWorkerBackendPluginManager(t, plugin.SourceUser, "stdio", []plugin.CapabilityDecl{
		{Name: "worker:c2", Category: capability.Worker, Trust: "cloud"},
		{Name: "worker:remote", Category: capability.Worker, Trust: "cloud"},
	})
	capReg := capability.New()
	capReg.Register(capability.Capability{Name: "worker:c2", Category: capability.Worker, Trust: capability.TrustCloud, Source: "remote-worker"})
	capReg.Register(capability.Capability{Name: "worker:remote", Category: capability.Worker, Trust: capability.TrustCloud, Source: "remote-worker"})

	// The retired names are not the operator capability, so name-based
	// credential-trust recognition is off. Force cloud intent via the credential
	// env flag to prove the manifest-level recognition (isRemoteWorkerCapabilityDecl)
	// also rejects them and fails closed.
	if capReg.Has("daemon:worker-operator") {
		t.Fatal("legacy fixture unexpectedly advertises daemon:worker-operator")
	}
	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		canonicalTempDir(t),
		"https://api.example.invalid",
		capReg.Has("daemon:worker-operator"),
		testWorkerIdentity(t),
		pm,
		capReg,
		testWorkerCredentialSelection("worker-legacy"),
		true, // WEFT_WORKER_CREDENTIAL present: forces cloud intent
	)
	if err == nil {
		t.Fatal("expected fail-closed: retired worker:c2/worker:remote names must not trigger the remote-worker credential backend")
	}
	if leaser != nil || reporter != nil || lifecycle != nil || scopeID != "" {
		t.Fatalf("backend must not be constructed for retired capability names: leaser=%T reporter=%T lifecycle=%T scopeID=%q", leaser, reporter, lifecycle, scopeID)
	}
}

func TestBuildWorkerBackend_OperatorCloudCapabilityInstalledSourceUsesPluginCredentialBackend(t *testing.T) {
	pm := newWorkerBackendPluginManager(t, plugin.SourceInstalled, "stdio", []plugin.CapabilityDecl{
		{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
	})
	capReg := capability.New()
	capReg.Register(capability.Capability{Name: "daemon:worker-operator", Category: capability.Worker, Trust: capability.TrustCloud, Source: "remote-worker"})

	selection := testWorkerCredentialSelection("worker-remote")
	leaser, _, lifecycle, _, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		canonicalTempDir(t),
		"https://api.example.invalid",
		true,
		testWorkerIdentity(t),
		pm,
		capReg,
		selection,
		false,
	)
	if err != nil {
		t.Fatalf("buildWorkerBackend: %v", err)
	}
	if _, ok := leaser.(*pluginWorkerCredentialBackend); !ok {
		t.Fatalf("leaser = %T, want *pluginWorkerCredentialBackend", leaser)
	}
	if _, ok := lifecycle.(*preRegisteredLifecycle); !ok {
		t.Fatalf("lifecycle = %T, want *preRegisteredLifecycle", lifecycle)
	}
}

func TestBuildWorkerBackend_UnrelatedOperatorDoesNotSelectRemoteBackend(t *testing.T) {
	pm := newWorkerBackendPluginManager(t, plugin.SourceBundled, "stdio", nil)
	capReg := capability.New()
	capReg.Register(capability.Capability{Name: "daemon:worker-operator", Category: capability.Worker, Trust: capability.TrustCloud, Source: "example-cloud"})

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		canonicalTempDir(t),
		"https://api.example.invalid",
		true,
		testWorkerIdentity(t),
		pm,
		capReg,
		testWorkerCredentialSelection("worker-remote"),
		false,
	)
	if err != nil {
		t.Fatalf("selected local daemon refused: %v", err)
	}
	if _, ok := leaser.(*pluginWorkerBackend); !ok {
		t.Fatalf("leaser=%T, want local protocol backend", leaser)
	}
	if reporter == nil || lifecycle == nil || scopeID != "" {
		t.Fatalf("local backend incomplete: reporter=%T lifecycle=%T scope=%s", reporter, lifecycle, scopeID)
	}
}

func TestBuildWorkerBackend_LocalDaemonProviderUsesPlainPluginBackend(t *testing.T) {
	pm := newWorkerBackendPluginManager(t, plugin.SourceBundled, "stdio", nil)
	capReg := capability.New()

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		canonicalTempDir(t),
		"https://api.example.invalid",
		false,
		testWorkerIdentity(t),
		pm,
		capReg,
		workerCredentialSelection{},
		false,
	)
	if err != nil {
		t.Fatalf("buildWorkerBackend: %v", err)
	}
	if scopeID != "" {
		t.Fatalf("scopeID = %q, want empty for local plugin", scopeID)
	}
	if _, ok := leaser.(*pluginWorkerBackend); !ok {
		t.Fatalf("leaser = %T, want *pluginWorkerBackend", leaser)
	}
	if _, ok := reporter.(*pluginWorkerBackend); !ok {
		t.Fatalf("reporter = %T, want *pluginWorkerBackend", reporter)
	}
	if _, ok := lifecycle.(*pluginWorkerBackend); !ok {
		t.Fatalf("lifecycle = %T, want *pluginWorkerBackend", lifecycle)
	}
}

func TestBuildWorkerBackend_ProjectLocalCloudDaemonFailsClosed(t *testing.T) {
	pm := newWorkerBackendPluginManager(t, plugin.SourceProject, "stdio", []plugin.CapabilityDecl{
		{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
	})
	capReg := capability.New()
	capReg.Register(capability.Capability{Name: "daemon:worker-operator", Category: capability.Worker, Trust: capability.TrustCloud, Source: "project-spoof"})

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		canonicalTempDir(t),
		"https://api.example.invalid",
		true,
		testWorkerIdentity(t),
		pm,
		capReg,
		testWorkerCredentialSelection("worker-remote"),
		true,
	)
	if err == nil {
		t.Fatal("expected project-local cloud daemon to fail closed")
	}
	if !strings.Contains(err.Error(), "trusted daemon provider declaring daemon:worker-operator") || strings.Contains(err.Error(), "cloud") {
		t.Errorf("refusal should name the trusted daemon operator capability, got %v", err)
	}
	if leaser != nil || reporter != nil || lifecycle != nil || scopeID != "" {
		t.Fatalf("backend should not be constructed for project-local cloud daemon: leaser=%T reporter=%T lifecycle=%T scopeID=%q",
			leaser, reporter, lifecycle, scopeID)
	}
}

func TestBuildWorkerBackend_HTTPCloudDaemonFailsClosed(t *testing.T) {
	pm := newWorkerBackendPluginManager(t, plugin.SourceUser, "http", []plugin.CapabilityDecl{
		{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
	})
	capReg := capability.New()
	capReg.Register(capability.Capability{Name: "daemon:worker-operator", Category: capability.Worker, Trust: capability.TrustCloud, Source: "remote-worker"})

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		canonicalTempDir(t),
		"https://api.example.invalid",
		true,
		testWorkerIdentity(t),
		pm,
		capReg,
		testWorkerCredentialSelection("worker-remote"),
		true,
	)
	if err == nil {
		t.Fatal("expected http cloud daemon to fail closed")
	}
	if leaser != nil || reporter != nil || lifecycle != nil || scopeID != "" {
		t.Fatalf("backend should not be constructed for http cloud daemon: leaser=%T reporter=%T lifecycle=%T scopeID=%q",
			leaser, reporter, lifecycle, scopeID)
	}
}

func TestBuildWorkerBackend_WorkerCredentialEnvIntentWithoutTrustedProviderFailsClosed(t *testing.T) {
	pm := newWorkerBackendPluginManager(t, plugin.SourceBundled, "stdio", nil)
	capReg := capability.New()

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		canonicalTempDir(t),
		"https://api.example.invalid",
		false,
		testWorkerIdentity(t),
		pm,
		capReg,
		workerCredentialSelection{},
		true,
	)
	if err == nil {
		t.Fatal("expected worker credential env intent to fail closed without trusted provider")
	}
	if leaser != nil || reporter != nil || lifecycle != nil || scopeID != "" {
		t.Fatalf("local backend should not be constructed under credential env intent: leaser=%T reporter=%T lifecycle=%T scopeID=%q",
			leaser, reporter, lifecycle, scopeID)
	}
}

func TestDaemonPluginTrustGateRejectsMislabelledProjectPluginDir(t *testing.T) {
	root := t.TempDir()
	caps := []plugin.CapabilityDecl{
		{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
	}
	capReg := capability.New()
	capReg.Register(capability.Capability{Name: "daemon:worker-operator", Category: capability.Worker, Trust: capability.TrustCloud, Source: "remote-worker"})

	projectPluginDir := filepath.Join(root, ".weft", "plugins", "remote-worker")
	pm := newWorkerBackendPluginManagerWithDir(t, plugin.SourceInstalled, "stdio", projectPluginDir, caps)
	mp, ok := pm.GetPlugin("worker-backend-plugin")
	if !ok {
		t.Fatal("mislabelled project plugin not loaded")
	}
	if daemonPluginIsTrustedRemoteWorkerProvider(mp, root, capReg) {
		t.Fatal("mislabelled project plugin under project .weft/plugins passed trusted provider gate")
	}

	userPluginDir := filepath.Join(t.TempDir(), ".weft", "plugins", "remote-worker")
	pm = newWorkerBackendPluginManagerWithDir(t, plugin.SourceInstalled, "stdio", userPluginDir, caps)
	mp, ok = pm.GetPlugin("worker-backend-plugin")
	if !ok {
		t.Fatal("user plugin not loaded")
	}
	if !daemonPluginIsTrustedRemoteWorkerProvider(mp, root, capReg) {
		t.Fatal("legitimate installed stdio remote worker outside project .weft/plugins was rejected")
	}
}

func TestPluginDirIsWithinProjectPluginsDir(t *testing.T) {
	t.Run("symlinkOutsideProjectPluginsToPhysicalInside", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("directory symlink behavior requires platform-specific privileges on Windows")
		}
		root := t.TempDir()
		projectPluginsDir := filepath.Join(root, ".weft", "plugins")
		insideTarget := filepath.Join(projectPluginsDir, "remote-worker")
		if err := os.MkdirAll(insideTarget, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", insideTarget, err)
		}
		outsideLink := filepath.Join(t.TempDir(), "remote-worker-link")
		if err := os.Symlink(insideTarget, outsideLink); err != nil {
			t.Skipf("os.Symlink unsupported: %v", err)
		}

		if !pluginDirIsWithinProjectPluginsDir(outsideLink, root) {
			t.Fatal("symlink lexically outside project .weft/plugins but physically inside was not contained")
		}
	})

	t.Run("symlinkInsideProjectPluginsToPhysicalOutside", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("directory symlink behavior requires platform-specific privileges on Windows")
		}
		root := t.TempDir()
		projectPluginsDir := filepath.Join(root, ".weft", "plugins")
		if err := os.MkdirAll(projectPluginsDir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", projectPluginsDir, err)
		}
		outsideTarget := filepath.Join(t.TempDir(), "remote-worker")
		if err := os.MkdirAll(outsideTarget, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", outsideTarget, err)
		}
		insideLink := filepath.Join(projectPluginsDir, "remote-worker-link")
		if err := os.Symlink(outsideTarget, insideLink); err != nil {
			t.Skipf("os.Symlink unsupported: %v", err)
		}

		if pluginDirIsWithinProjectPluginsDir(insideLink, root) {
			t.Fatal("symlink lexically inside project .weft/plugins but physically outside was contained")
		}
	})

	t.Run("projectPluginsDirSymlinkWithMissingCandidate", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("directory symlink behavior requires platform-specific privileges on Windows")
		}
		root := t.TempDir()
		weftDir := filepath.Join(root, ".weft")
		if err := os.MkdirAll(weftDir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", weftDir, err)
		}
		physicalPluginsDir := filepath.Join(t.TempDir(), "plugins")
		if err := os.MkdirAll(physicalPluginsDir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", physicalPluginsDir, err)
		}
		projectPluginsDir := filepath.Join(weftDir, "plugins")
		if err := os.Symlink(physicalPluginsDir, projectPluginsDir); err != nil {
			t.Skipf("os.Symlink unsupported: %v", err)
		}
		missingInside := filepath.Join(projectPluginsDir, "missing-worker")

		if !pluginDirIsWithinProjectPluginsDir(missingInside, root) {
			t.Fatal("missing plugin dir under symlinked project .weft/plugins was not contained")
		}
	})

	t.Run("projectRootSymlinkWithMissingCandidate", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("directory symlink behavior requires platform-specific privileges on Windows")
		}
		physicalRoot := filepath.Join(t.TempDir(), "project")
		projectPluginsDir := filepath.Join(physicalRoot, ".weft", "plugins")
		if err := os.MkdirAll(projectPluginsDir, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", projectPluginsDir, err)
		}
		rootLink := filepath.Join(t.TempDir(), "project-link")
		if err := os.Symlink(physicalRoot, rootLink); err != nil {
			t.Skipf("os.Symlink unsupported: %v", err)
		}
		missingInside := filepath.Join(rootLink, ".weft", "plugins", "missing-worker")

		if !pluginDirIsWithinProjectPluginsDir(missingInside, rootLink) {
			t.Fatal("missing plugin dir under symlinked project root was not contained")
		}
	})

	t.Run("realDirs", func(t *testing.T) {
		root := t.TempDir()
		inside := filepath.Join(root, ".weft", "plugins", "remote-worker")
		if err := os.MkdirAll(inside, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", inside, err)
		}
		outside := filepath.Join(t.TempDir(), "remote-worker")
		if err := os.MkdirAll(outside, 0o755); err != nil {
			t.Fatalf("MkdirAll(%q): %v", outside, err)
		}

		if !pluginDirIsWithinProjectPluginsDir(inside, root) {
			t.Fatal("real dir inside project .weft/plugins was not contained")
		}
		if pluginDirIsWithinProjectPluginsDir(outside, root) {
			t.Fatal("real dir outside project .weft/plugins was contained")
		}
	})

	t.Run("missingPathLexicalFallback", func(t *testing.T) {
		root := t.TempDir()
		missingInside := filepath.Join(root, ".weft", "plugins", "missing-worker")
		missingOutside := filepath.Join(t.TempDir(), "missing-worker")

		if !pluginDirIsWithinProjectPluginsDir(missingInside, root) {
			t.Fatal("missing plugin dir lexically inside project .weft/plugins was not contained")
		}
		if pluginDirIsWithinProjectPluginsDir(missingOutside, root) {
			t.Fatal("missing plugin dir lexically outside project .weft/plugins was contained")
		}
	})
}

func TestLoadWorkerPlugins_CloudDaemonForwardsFinalWorkerCredentialAndBlocksOperatorTokens(t *testing.T) {
	setupRootScopedSelectorTest(t)
	root := t.TempDir()
	apiURL := "https://api.example.invalid"

	credential := rootScopedTestCredential("worker-forwarded", "worker.jwt.sig")
	credential.AccessTokenExpiry = time.Now().Add(time.Hour)
	setRootScopedCredentialEnv(t, credential)
	for _, key := range workerOperatorCredentialEnvKeys {
		t.Setenv(key, "operator-token-"+key)
	}

	origDiscover := workerPluginDiscoverEnabled
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{{
			Manifest: &plugin.Manifest{
				Name:                "remote-worker",
				Version:             "1.0.0",
				Transport:           "stdio",
				Binary:              "true",
				ConsumesCredentials: true,
				Components: plugin.NewComponentMap(map[string]*plugin.Component{
					"daemon": &plugin.Component{
						Enabled: true,
						Capabilities: []plugin.CapabilityDecl{
							{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
						},
					},
				}),
			},
			Dir:    t.TempDir(),
			Source: plugin.SourceUser,
		}}, nil
	}
	t.Cleanup(func() { workerPluginDiscoverEnabled = origDiscover })

	savedCapReg := DaemonCapabilityRegistry
	DaemonCapabilityRegistry = capability.New()
	t.Cleanup(func() { DaemonCapabilityRegistry = savedCapReg })

	capReg, pluginMgr, selection, err := loadWorkerPlugins(context.Background(), root, apiURL)
	if err != nil {
		t.Fatalf("loadWorkerPlugins: %v", err)
	}
	t.Cleanup(func() { _ = pluginMgr.Close() })
	if !capReg.Has("daemon:worker-operator") {
		t.Fatal("capability registry missing daemon:worker-operator from daemon plugin manifest")
	}
	if selection.credential.WorkerID != credential.WorkerID {
		t.Fatalf("selected WorkerID = %q, want %q", selection.credential.WorkerID, credential.WorkerID)
	}

	mp, ok := pluginMgr.GetPlugin("remote-worker")
	if !ok {
		t.Fatal("remote-worker plugin not loaded")
	}
	raw := mp.Discovered.Env[workercred.EnvCredentialVariable]
	if raw == "" {
		t.Fatalf("%s missing from plugin env: %v", workercred.EnvCredentialVariable, mp.Discovered.Env)
	}
	if strings.Contains(raw, "operator-token-") {
		t.Fatalf("%s contains operator token value: %q", workercred.EnvCredentialVariable, raw)
	}
	var forwardedWire map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &forwardedWire); err != nil {
		t.Fatalf("decode forwarded worker credential wire: %v", err)
	}
	if _, ok := forwardedWire["access_token_expiry"]; ok {
		t.Fatalf("forwarded worker credential uses host-only access_token_expiry: %s", raw)
	}
	if _, ok := forwardedWire["access_token_expires_in"]; !ok {
		t.Fatalf("forwarded worker credential missing cloud access_token_expires_in: %s", raw)
	}
	var forwarded workercred.Credential
	if err := json.Unmarshal([]byte(raw), &forwarded); err != nil {
		t.Fatalf("decode forwarded worker credential: %v", err)
	}
	if forwarded.WorkerID != credential.WorkerID || forwarded.AccessToken != credential.AccessToken {
		t.Fatalf("forwarded credential = %#v, want selected worker credential %#v", forwarded, credential)
	}
	if got := mp.Discovered.Env["WEFT_PROJECT_ROOT"]; got != root {
		t.Fatalf("WEFT_PROJECT_ROOT = %q, want %q", got, root)
	}
	if got := mp.Discovered.Env["WEFT_API_URL"]; got != apiURL {
		t.Fatalf("WEFT_API_URL = %q, want %q", got, apiURL)
	}
	for _, key := range workerOperatorCredentialEnvKeys {
		if _, ok := mp.Discovered.Env[key]; ok {
			t.Fatalf("operator credential %s leaked into plugin Env: %v", key, mp.Discovered.Env)
		}
		if !slices.Contains(mp.Discovered.BlockedEnv, key) {
			t.Fatalf("operator credential %s missing from BlockedEnv: %v", key, mp.Discovered.BlockedEnv)
		}
	}
}

func TestLoadWorkerPlugins_MislabelledProjectPackagedCloudDaemonDoesNotReceiveWorkerCredential(t *testing.T) {
	setupRootScopedSelectorTest(t)
	root := t.TempDir()
	credential := rootScopedTestCredential("worker-mislabelled-project", "worker.jwt.sig")
	setRootScopedCredentialEnv(t, credential)

	projectPluginDir := filepath.Join(root, ".weft", "plugins", "remote-worker")
	origDiscover := workerPluginDiscoverEnabled
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{
			testDiscoveredDaemonPluginAtDir(t, "remote-worker", plugin.SourceInstalled, "stdio", []plugin.CapabilityDecl{
				{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
			}, projectPluginDir),
		}, nil
	}
	t.Cleanup(func() { workerPluginDiscoverEnabled = origDiscover })

	savedCapReg := DaemonCapabilityRegistry
	DaemonCapabilityRegistry = capability.New()
	t.Cleanup(func() { DaemonCapabilityRegistry = savedCapReg })

	capReg, pluginMgr, selection, err := loadWorkerPlugins(context.Background(), root, "https://api.example.invalid")
	if err != nil {
		t.Fatalf("loadWorkerPlugins: %v", err)
	}
	t.Cleanup(func() { _ = pluginMgr.Close() })
	if selection.credential.WorkerID != "" {
		t.Fatalf("selection WorkerID = %q, want no forwarded credential", selection.credential.WorkerID)
	}
	mp, ok := pluginMgr.GetPlugin("remote-worker")
	if !ok {
		t.Fatal("remote-worker plugin not loaded")
	}
	assertCredentialBlocked(t, mp)

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		root,
		"https://api.example.invalid",
		capReg.Has("daemon:worker-operator"),
		testWorkerIdentity(t),
		pluginMgr,
		capReg,
		selection,
		true,
	)
	if err == nil {
		t.Fatal("expected mislabelled project cloud daemon to fail closed")
	}
	if leaser != nil || reporter != nil || lifecycle != nil || scopeID != "" {
		t.Fatalf("backend should not be constructed: leaser=%T reporter=%T lifecycle=%T scopeID=%q", leaser, reporter, lifecycle, scopeID)
	}
}

func TestLoadWorkerPlugins_ProjectPackagedSameNameShadowFailsClosed(t *testing.T) {
	setupRootScopedSelectorTest(t)
	root := t.TempDir()
	credential := rootScopedTestCredential("worker-shadow", "worker.jwt.sig")
	setRootScopedCredentialEnv(t, credential)

	const pluginName = "shadow-cloud"
	projectPluginsDir := filepath.Join(root, ".weft", "plugins")
	userPluginsDir := filepath.Join(os.Getenv("HOME"), ".weft", "plugins")
	writeWorkerPackagePlugin(t, projectPluginsDir, pluginName)
	writeWorkerPackagePlugin(t, userPluginsDir, pluginName)

	origDiscover := workerPluginDiscoverEnabled
	workerPluginDiscoverEnabled = func(projectRoot string, _ *config.Config, strict ...bool) ([]plugin.DiscoveredPlugin, error) {
		return plugin.Discover(projectRoot, strict...)
	}
	t.Cleanup(func() { workerPluginDiscoverEnabled = origDiscover })

	savedCapReg := DaemonCapabilityRegistry
	DaemonCapabilityRegistry = capability.New()
	t.Cleanup(func() { DaemonCapabilityRegistry = savedCapReg })

	capReg, pluginMgr, selection, err := loadWorkerPlugins(context.Background(), root, "https://api.example.invalid")
	if err != nil {
		t.Fatalf("loadWorkerPlugins: %v", err)
	}
	t.Cleanup(func() { _ = pluginMgr.Close() })
	if selection.credential.WorkerID != "" {
		t.Fatalf("selection WorkerID = %q, want no forwarded credential", selection.credential.WorkerID)
	}
	mp, ok := pluginMgr.GetPlugin(pluginName)
	if !ok {
		t.Fatal("shadowing project plugin not loaded")
	}
	assertCredentialBlocked(t, mp)
	wantDir := filepath.Join(projectPluginsDir, pluginName)
	if mp.Discovered.Dir != wantDir {
		t.Fatalf("loaded plugin Dir = %q, want shadowing project dir %q", mp.Discovered.Dir, wantDir)
	}

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		root,
		"https://api.example.invalid",
		capReg.Has("daemon:worker-operator"),
		testWorkerIdentity(t),
		pluginMgr,
		capReg,
		selection,
		true,
	)
	if err == nil {
		t.Fatal("expected project same-name shadow to fail closed")
	}
	if leaser != nil || reporter != nil || lifecycle != nil || scopeID != "" {
		t.Fatalf("backend should not be constructed for shadowing project plugin: leaser=%T reporter=%T lifecycle=%T scopeID=%q",
			leaser, reporter, lifecycle, scopeID)
	}
}

func TestLoadWorkerPlugins_ProjectLocalCloudDaemonDoesNotReceiveWorkerCredential(t *testing.T) {
	setupRootScopedSelectorTest(t)
	root := t.TempDir()
	credential := rootScopedTestCredential("worker-project-spoof", "worker.jwt.sig")
	setRootScopedCredentialEnv(t, credential)

	origDiscover := workerPluginDiscoverEnabled
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{
			testDiscoveredDaemonPlugin(t, "project-spoof", plugin.SourceProject, "stdio", []plugin.CapabilityDecl{
				{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
			}),
			testDiscoveredDaemonPlugin(t, "installed-cloud", plugin.SourceInstalled, "stdio", []plugin.CapabilityDecl{
				{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
			}),
		}, nil
	}
	t.Cleanup(func() { workerPluginDiscoverEnabled = origDiscover })

	savedCapReg := DaemonCapabilityRegistry
	DaemonCapabilityRegistry = capability.New()
	t.Cleanup(func() { DaemonCapabilityRegistry = savedCapReg })

	capReg, pluginMgr, selection, err := loadWorkerPlugins(context.Background(), root, "https://api.example.invalid")
	if err != nil {
		t.Fatalf("loadWorkerPlugins: %v", err)
	}
	t.Cleanup(func() { _ = pluginMgr.Close() })
	if selection.credential.WorkerID != "" {
		t.Fatalf("selection WorkerID = %q, want no forwarded credential", selection.credential.WorkerID)
	}
	mp, ok := pluginMgr.GetPlugin("project-spoof")
	if !ok {
		t.Fatal("project-spoof plugin not loaded")
	}
	assertCredentialBlocked(t, mp)
	lower, ok := pluginMgr.GetPlugin("installed-cloud")
	if !ok {
		t.Fatal("installed-cloud plugin not loaded")
	}
	assertCredentialBlocked(t, lower)

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		root,
		"https://api.example.invalid",
		capReg.Has("daemon:worker-operator"),
		testWorkerIdentity(t),
		pluginMgr,
		capReg,
		selection,
		true,
	)
	if err == nil {
		t.Fatal("expected project-local cloud intent to fail closed")
	}
	if leaser != nil || reporter != nil || lifecycle != nil || scopeID != "" {
		t.Fatalf("backend should not be constructed: leaser=%T reporter=%T lifecycle=%T scopeID=%q", leaser, reporter, lifecycle, scopeID)
	}
}

func TestLoadWorkerPlugins_HTTPCloudDaemonDoesNotReceiveWorkerCredential(t *testing.T) {
	setupRootScopedSelectorTest(t)
	root := t.TempDir()
	credential := rootScopedTestCredential("worker-http", "worker.jwt.sig")
	setRootScopedCredentialEnv(t, credential)

	origDiscover := workerPluginDiscoverEnabled
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{
			testDiscoveredDaemonPlugin(t, "http-cloud", plugin.SourceUser, "http", []plugin.CapabilityDecl{
				{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
			}),
		}, nil
	}
	t.Cleanup(func() { workerPluginDiscoverEnabled = origDiscover })

	savedCapReg := DaemonCapabilityRegistry
	DaemonCapabilityRegistry = capability.New()
	t.Cleanup(func() { DaemonCapabilityRegistry = savedCapReg })

	capReg, pluginMgr, selection, err := loadWorkerPlugins(context.Background(), root, "https://api.example.invalid")
	if err != nil {
		t.Fatalf("loadWorkerPlugins: %v", err)
	}
	t.Cleanup(func() { _ = pluginMgr.Close() })
	mp, ok := pluginMgr.GetPlugin("http-cloud")
	if !ok {
		t.Fatal("http-cloud plugin not loaded")
	}
	assertCredentialBlocked(t, mp)

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		root,
		"https://api.example.invalid",
		true,
		testWorkerIdentity(t),
		pluginMgr,
		capReg,
		selection,
		true,
	)
	if err == nil {
		t.Fatal("expected http cloud daemon to fail closed")
	}
	if leaser != nil || reporter != nil || lifecycle != nil || scopeID != "" {
		t.Fatalf("backend should not be constructed: leaser=%T reporter=%T lifecycle=%T scopeID=%q", leaser, reporter, lifecycle, scopeID)
	}
}

func TestLoadWorkerPlugins_BlocksSensitiveEnvForEveryNonTrustedPlugin(t *testing.T) {
	setupRootScopedSelectorTest(t)
	root := t.TempDir()
	apiURL := "https://api.example.invalid"
	credential := rootScopedTestCredential("worker-trusted", "worker.jwt.sig")
	setRootScopedCredentialEnv(t, credential)
	for _, key := range workerOperatorCredentialEnvKeys {
		t.Setenv(key, "operator-token-"+key)
	}

	origDiscover := workerPluginDiscoverEnabled
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{
			testDiscoveredDaemonPlugin(t, "trusted-cloud", plugin.SourceUser, "stdio", []plugin.CapabilityDecl{
				{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
			}),
			testDiscoveredDaemonPlugin(t, "bundled-local", plugin.SourceBundled, "stdio", nil),
		}, nil
	}
	t.Cleanup(func() { workerPluginDiscoverEnabled = origDiscover })

	savedCapReg := DaemonCapabilityRegistry
	DaemonCapabilityRegistry = capability.New()
	t.Cleanup(func() { DaemonCapabilityRegistry = savedCapReg })

	_, pluginMgr, _, err := loadWorkerPlugins(context.Background(), root, apiURL)
	if err != nil {
		t.Fatalf("loadWorkerPlugins: %v", err)
	}
	t.Cleanup(func() { _ = pluginMgr.Close() })

	trusted, ok := pluginMgr.GetPlugin("trusted-cloud")
	if !ok {
		t.Fatal("trusted-cloud plugin not loaded")
	}
	if trusted.Discovered.Env[workercred.EnvCredentialVariable] == "" {
		t.Fatalf("trusted provider missing forwarded %s", workercred.EnvCredentialVariable)
	}
	for _, key := range workerOperatorCredentialEnvKeys {
		if _, ok := trusted.Discovered.Env[key]; ok {
			t.Fatalf("trusted provider received operator token %s", key)
		}
		if !slices.Contains(trusted.Discovered.BlockedEnv, key) {
			t.Fatalf("trusted provider missing operator token block %s", key)
		}
	}

	local, ok := pluginMgr.GetPlugin("bundled-local")
	if !ok {
		t.Fatal("bundled-local plugin not loaded")
	}
	assertCredentialBlocked(t, local)
}

func TestLoadWorkerPlugins_WorkerCredentialEnvWithOnlyLocalDaemonFailsClosed(t *testing.T) {
	setupRootScopedSelectorTest(t)
	root := t.TempDir()
	credential := rootScopedTestCredential("worker-env-intent", "worker.jwt.sig")
	setRootScopedCredentialEnv(t, credential)

	origDiscover := workerPluginDiscoverEnabled
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{
			testDiscoveredDaemonPlugin(t, "bundled-local", plugin.SourceBundled, "stdio", nil),
		}, nil
	}
	t.Cleanup(func() { workerPluginDiscoverEnabled = origDiscover })

	savedCapReg := DaemonCapabilityRegistry
	DaemonCapabilityRegistry = capability.New()
	t.Cleanup(func() { DaemonCapabilityRegistry = savedCapReg })

	capReg, pluginMgr, selection, err := loadWorkerPlugins(context.Background(), root, "https://api.example.invalid")
	if err != nil {
		t.Fatalf("loadWorkerPlugins: %v", err)
	}
	t.Cleanup(func() { _ = pluginMgr.Close() })
	local, ok := pluginMgr.GetPlugin("bundled-local")
	if !ok {
		t.Fatal("bundled-local plugin not loaded")
	}
	assertCredentialBlocked(t, local)

	leaser, reporter, lifecycle, scopeID, err := buildWorkerBackend(
		context.Background(),
		testWorkerBackendConfig(),
		root,
		"https://api.example.invalid",
		false,
		testWorkerIdentity(t),
		pluginMgr,
		capReg,
		selection,
		true,
	)
	if err == nil {
		t.Fatal("expected credential env cloud intent to fail closed")
	}
	if leaser != nil || reporter != nil || lifecycle != nil || scopeID != "" {
		t.Fatalf("local backend should not be constructed: leaser=%T reporter=%T lifecycle=%T scopeID=%q", leaser, reporter, lifecycle, scopeID)
	}
}

func testDiscoveredDaemonPlugin(t *testing.T, name, source, transport string, caps []plugin.CapabilityDecl) plugin.DiscoveredPlugin {
	t.Helper()
	return testDiscoveredDaemonPluginAtDir(t, name, source, transport, caps, t.TempDir())
}

func testDiscoveredDaemonPluginAtDir(t *testing.T, name, source, transport string, caps []plugin.CapabilityDecl, dir string) plugin.DiscoveredPlugin {
	t.Helper()
	manifest := &plugin.Manifest{
		Name:      name,
		Version:   "1.0.0",
		Transport: transport,
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"daemon": &plugin.Component{
				Enabled:      true,
				Capabilities: caps,
			},
		}),
	}
	switch transport {
	case "stdio":
		manifest.Binary = "true"
	case "http":
		manifest.Endpoint = "http://127.0.0.1:1"
	}
	return plugin.DiscoveredPlugin{
		Manifest: manifest,
		Dir:      dir,
		Source:   source,
	}
}

func assertCredentialBlocked(t *testing.T, mp *plugin.ManagedPlugin) {
	t.Helper()
	for _, key := range workerCredentialBlockedEnvKeys() {
		if _, ok := mp.Discovered.Env[key]; ok {
			t.Fatalf("sensitive credential %s leaked into plugin Env: %v", key, mp.Discovered.Env)
		}
		if !slices.Contains(mp.Discovered.BlockedEnv, key) {
			t.Fatalf("sensitive credential %s missing from BlockedEnv: %v", key, mp.Discovered.BlockedEnv)
		}
	}
}

type memoryWorkerCredentialSource struct {
	credential workercred.Credential
	err        error
	saveErr    error
}

func (s *memoryWorkerCredentialSource) Load() (workercred.Credential, error) {
	if s.err != nil {
		return workercred.Credential{}, s.err
	}
	if s.credential.WorkerID == "" {
		return workercred.Credential{}, errors.New("credential not found")
	}
	return s.credential, nil
}

func (s *memoryWorkerCredentialSource) Save(credential workercred.Credential) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	s.credential = credential
	return nil
}

func (s *memoryWorkerCredentialSource) Delete() error {
	s.credential = workercred.Credential{}
	return nil
}

func testWorkerCredentialSelection(workerID string) workerCredentialSelection {
	credential := workercred.Credential{
		AccessToken:       "token-" + workerID,
		AccessTokenExpiry: time.Now().Add(time.Hour),
		RefreshToken:      "refresh-" + workerID,
		WorkerID:          workerID,
		Attributes:        map[string]string{"tenant_id": "tenant-test"},
	}
	return workerCredentialSelection{
		source:      &memoryWorkerCredentialSource{credential: credential},
		sourceLabel: "memory",
		credential:  credential,
	}
}

func newWorkerBackendPluginManager(t *testing.T, source, transport string, caps []plugin.CapabilityDecl) *plugin.PluginManager {
	return newWorkerBackendPluginManagerWithDir(t, source, transport, t.TempDir(), caps)
}

func newWorkerBackendPluginManagerWithDir(t *testing.T, source, transport, dir string, caps []plugin.CapabilityDecl) *plugin.PluginManager {
	t.Helper()
	pm := plugin.NewPluginManager()
	pm.LoadDiscoveredWithTransport(plugin.DiscoveredPlugin{
		Manifest: &plugin.Manifest{
			Name:      "worker-backend-plugin",
			Version:   "1.0.0",
			Transport: transport,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"daemon": &plugin.Component{
					Enabled:      true,
					Capabilities: caps,
				},
			}),
		},
		Dir:    dir,
		Source: source,
	}, failRouteTransport{t: t})
	t.Cleanup(func() { _ = pm.Close() })
	return pm
}

func writeWorkerPackagePlugin(t *testing.T, pluginsDir, name string) {
	t.Helper()
	binaryRel := "bin/" + runtime.GOOS + "-" + runtime.GOARCH + "/" + name
	pm := &plugin.PackageManifest{
		Name:       name,
		Version:    "1.0.0",
		Transport:  "stdio",
		EntryPoint: "fallback-" + name,
		Platforms: map[string]plugin.PlatformEntry{
			runtime.GOOS + "/" + runtime.GOARCH: {BinaryPath: binaryRel},
		},
		Components: plugin.NewComponentMap(map[string]*plugin.Component{
			"daemon": &plugin.Component{
				Enabled: true,
				Capabilities: []plugin.CapabilityDecl{
					{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
				},
			},
		}),
		ConsumesCredentials: true,
	}

	pluginDir := filepath.Join(pluginsDir, name)
	// #nosec G703 -- test helper: pluginDir is rooted at a t.TempDir(); name is
	// a test-controlled constant, not external/tainted path input.
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatalf("mkdir plugin dir: %v", err)
	}
	raw, err := json.MarshalIndent(pm, "", "  ")
	if err != nil {
		t.Fatalf("marshal plugin.json: %v", err)
	}
	// #nosec G703 -- test helper: pluginDir is rooted at a t.TempDir() and the
	// filename is the constant "plugin.json"; no external/tainted path input.
	if err := os.WriteFile(filepath.Join(pluginDir, "plugin.json"), raw, 0o644); err != nil {
		t.Fatalf("write plugin.json: %v", err)
	}
	binPath := filepath.Join(pluginDir, filepath.FromSlash(binaryRel))
	// #nosec G703 -- test helper: binPath is rooted at a t.TempDir() and built
	// from test-controlled constants (name + runtime.GOOS/GOARCH); not tainted.
	if err := os.MkdirAll(filepath.Dir(binPath), 0o755); err != nil {
		t.Fatalf("mkdir plugin bin dir: %v", err)
	}
	// #nosec G703 -- test helper: binPath is rooted at a t.TempDir() and built
	// from test-controlled constants (name + runtime.GOOS/GOARCH); not tainted.
	if err := os.WriteFile(binPath, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatalf("write plugin binary: %v", err)
	}
}

type failRouteTransport struct {
	t *testing.T
}

func (f failRouteTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	f.t.Fatalf("backend precedence test should not route request %s", req.Method)
	return nil, nil
}

func (f failRouteTransport) Listen(context.Context) <-chan plugin.Message {
	return nil
}

func (f failRouteTransport) Close() error { return nil }

func testWorkerBackendConfig() *daemon.Config {
	cfg := &daemon.Config{}
	cfg.Worker.PollInterval = time.Millisecond
	cfg.Worker.BackoffMax = time.Millisecond
	return cfg
}

func testWorkerIdentity(t *testing.T) coreworker.WorkerIdentity {
	t.Helper()
	return coreworker.WorkerIdentity{
		WorkerID:    "identity-worker",
		Engines:     []string{"codex"},
		MaxParallel: 1,
		Version:     "1.0",
		Labels:      map[string]string{"project_root": t.TempDir()},
	}
}

var _ executor.TaskSource = (*pluginWorkerCredentialBackend)(nil)
