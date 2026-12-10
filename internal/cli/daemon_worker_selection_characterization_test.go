package cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

func TestWorkerSelection_LocalOwnerWithCredentialRefusesActionably(t *testing.T) {
	t.Run("load_then_select", func(t *testing.T) {
		root := characterizationCLIIsolation(t)
		setRootScopedCredentialEnv(t, rootScopedTestCredential("unrelated-worker", "unused.jwt.sig"))
		discovered := testDiscoveredDaemonPlugin(t, "local-owner", plugin.SourceProject, "http", nil)
		savedDiscover := workerPluginDiscoverEnabled
		workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
			return []plugin.DiscoveredPlugin{discovered}, nil
		}
		t.Cleanup(func() { workerPluginDiscoverEnabled = savedDiscover })
		savedRegistry := DaemonCapabilityRegistry
		DaemonCapabilityRegistry = capability.New()
		t.Cleanup(func() { DaemonCapabilityRegistry = savedRegistry })
		registry, manager, selection, err := loadWorkerPlugins(context.Background(), root, "")
		if err != nil {
			t.Fatalf("loadWorkerPlugins: %v", err)
		}
		t.Cleanup(func() { _ = manager.Close() })
		candidate, ok := manager.GetPlugin("local-owner")
		if !ok || candidate.State != plugin.StateActive {
			t.Fatalf("local candidate = %+v, present = %t; want reconciled active owner", candidate, ok)
		}
		if owner, ok := manager.OwnerForComponent("daemon"); !ok || owner != "local-owner" {
			t.Fatalf("daemon owner = %q present=%t; want reconciled local-owner", owner, ok)
		}
		assertCredentialBlocked(t, candidate)
		leaser, reporter, lifecycle, scope, err := buildWorkerBackend(context.Background(), testWorkerBackendConfig(), root, "", false,
			testWorkerIdentity(t), manager, registry, selection, os.Getenv(workercred.EnvCredentialVariable) != "")
		if err == nil || err.Error() != expectedLocalCredentialRefusal("local-owner") || leaser != nil || reporter != nil || lifecycle != nil || scope != "" {
			t.Fatalf("local selection with credential = (%T, %T, %T, %q, %v); want actionable refusal %q", leaser, reporter, lifecycle, scope, err, expectedLocalCredentialRefusal("local-owner"))
		}
	})

	t.Run("already_active_owner", func(t *testing.T) {
		root := characterizationCLIIsolation(t)
		setRootScopedCredentialEnv(t, rootScopedTestCredential("unrelated-worker", "unused.jwt.sig"))
		manager := newWorkerBackendPluginManager(t, plugin.SourceBundled, "stdio", nil)
		registry := capability.New()
		mode, err := resolveWorkerDaemonOwner(workerDaemonRouter(manager), root)
		if err != nil || mode.TrustedRemoteOperator {
			t.Fatalf("fixture owner mode = %+v, error = %v; want local owner", mode, err)
		}
		leaser, reporter, lifecycle, scope, err := buildWorkerBackend(context.Background(), testWorkerBackendConfig(), root, "", false,
			testWorkerIdentity(t), manager, registry, workerCredentialSelection{}, os.Getenv(workercred.EnvCredentialVariable) != "")
		if err == nil || err.Error() != expectedLocalCredentialRefusal(mode.Owner) || leaser != nil || reporter != nil || lifecycle != nil || scope != "" {
			t.Fatalf("active local owner with credential = (%T, %T, %T, %q, %v); want actionable refusal %q", leaser, reporter, lifecycle, scope, err, expectedLocalCredentialRefusal(mode.Owner))
		}
		// Control: the same owner selects the local backend when the credential is unset.
		t.Setenv(workercred.EnvCredentialVariable, "")
		leaser, _, _, _, err = buildWorkerBackend(context.Background(), testWorkerBackendConfig(), root, "", false,
			testWorkerIdentity(t), manager, registry, workerCredentialSelection{}, false)
		if _, ok := leaser.(*pluginWorkerBackend); err != nil || !ok {
			t.Fatalf("local owner control = %T, error = %v; want local plugin backend", leaser, err)
		}
	})
}

func expectedLocalCredentialRefusal(owner string) string {
	return workercred.EnvCredentialVariable + " is set, which requests a remote worker, but daemon owner " + owner +
		" is a local provider; unset " + workercred.EnvCredentialVariable + " to run a local worker, or activate a trusted remote worker provider"
}

func TestWorkerSelection_CredentialWithoutOwnerRefusesActionably(t *testing.T) {
	t.Parallel()
	root := canonicalTempDir(t)
	// The explicit true argument below already selects credential intent; no ambient reader runs before the absent-owner refusal.
	leaser, reporter, lifecycle, scope, err := buildWorkerBackend(context.Background(), testWorkerBackendConfig(), root, "", false,
		testWorkerIdentity(t), nil, capability.New(), workerCredentialSelection{}, true)
	want := expectedLocalCredentialRefusal("none configured")
	if err == nil || err.Error() != want || leaser != nil || reporter != nil || lifecycle != nil || scope != "" {
		t.Fatalf("credential without owner = (%T, %T, %T, %q, %v); want actionable refusal %q", leaser, reporter, lifecycle, scope, err, want)
	}
}

func TestWorkerSelection_UntrustedRemoteDeclarerRemainsBlockedAfterReconcile(t *testing.T) {
	// Reuse the existing protocol fixture; build before isolating HOME/cache paths.
	binary := filepath.Join(t.TempDir(), "remote-worker")
	build := exec.Command("go", "build", "-o", binary, "./testdata/root_scoped_plugin")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build stdio fixture: %v\n%s", err, out)
	}
	warmCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(warmCtx, binary).CombinedOutput(); err != nil {
		t.Fatalf("warm stdio fixture: %v\n%s", err, out)
	}

	root := characterizationCLIIsolation(t)
	setRootScopedCredentialEnv(t, rootScopedTestCredential("unrelated-worker", "unused.jwt.sig"))
	// Observe mode inherits ambient values: the explicit block must remove them.
	t.Setenv("WEFT_PLUGIN_ENV_MODE", "observe")
	capture := filepath.Join(root, "startup-credential-status")
	wrapper := filepath.Join(root, "untrusted-worker")
	var script strings.Builder
	script.WriteString("#!/bin/sh\n")
	for _, key := range workerCredentialBlockedEnvKeys() {
		t.Setenv(key, "blocked-test-value")
		script.WriteString("if [ \"${" + key + "+x}\" = x ]; then echo present > \"" + capture + "\"; exit 1; fi\n")
	}
	script.WriteString("echo blocked > \"" + capture + "\"\nexec \"" + binary + "\"\n")
	if err := os.WriteFile(wrapper, []byte(script.String()), 0700); err != nil {
		t.Fatal(err)
	}
	discovered := testDiscoveredDaemonPluginAtDir(t, "remote-worker", plugin.SourceProject, "stdio", []plugin.CapabilityDecl{
		{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
	}, root)
	discovered.Manifest.Binary = wrapper
	discovered.Manifest.ConsumesCredentials = true
	discovered.Env = map[string]string{}
	for _, key := range workerCredentialBlockedEnvKeys() {
		discovered.Env[key] = "blocked-explicit-value"
	}
	savedDiscover, savedRegistry := workerPluginDiscoverEnabled, DaemonCapabilityRegistry
	t.Cleanup(func() { workerPluginDiscoverEnabled, DaemonCapabilityRegistry = savedDiscover, savedRegistry })
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{discovered}, nil
	}
	DaemonCapabilityRegistry = capability.New()
	registry, manager, selected, err := loadWorkerPlugins(context.Background(), root, "")
	if err != nil {
		t.Fatalf("loadWorkerPlugins: %v", err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	candidate, ok := manager.GetPlugin("remote-worker")
	if !ok || candidate.State != plugin.StateActive {
		t.Fatalf("untrusted declarer = %+v present=%t; want active after Reconcile", candidate, ok)
	}
	if owner, ok := manager.OwnerForComponent("daemon"); !ok || owner != "remote-worker" {
		t.Fatalf("reconciled owner = %q present=%t", owner, ok)
	}
	assertCredentialBlocked(t, candidate)
	status, err := os.ReadFile(capture)
	if err != nil || string(status) != "blocked\n" {
		t.Fatalf("startup credential status=%q error=%v; worker and operator credentials must be blocked before startup", status, err)
	}
	if selected.source != nil || selected.credential.WorkerID != "" {
		t.Fatal("untrusted declarer must not receive a selected worker credential")
	}
	mode, err := resolveWorkerDaemonOwner(workerDaemonRouter(manager), root)
	if err != nil || mode.TrustedRemoteOperator || !daemonManifestHasRemoteWorkerCapability(candidate.Discovered.Manifest, registry) {
		t.Fatalf("owner mode=%+v error=%v; want untrusted remote declaration", mode, err)
	}
	leaser, reporter, lifecycle, scope, err := buildWorkerBackend(context.Background(), testWorkerBackendConfig(), root, "", true,
		testWorkerIdentity(t), manager, registry, selected, os.Getenv(workercred.EnvCredentialVariable) != "")
	want := "remote worker capability requires an active trusted daemon provider declaring daemon:worker-operator; refusing direct HTTP/local fallback"
	if err == nil || err.Error() != want || leaser != nil || reporter != nil || lifecycle != nil || scope != "" {
		t.Fatalf("untrusted remote declaration = (%T, %T, %T, %q, %v); want fail-closed refusal %q", leaser, reporter, lifecycle, scope, err, want)
	}
}

func TestWorkerSelection_UntrustedRemoteDeclarerWithoutCredentialRefuses(t *testing.T) {
	root := characterizationCLIIsolation(t)
	t.Setenv(workercred.EnvCredentialVariable, "")
	discovered := testDiscoveredDaemonPluginAtDir(t, "untrusted-owner", plugin.SourceProject, "http", []plugin.CapabilityDecl{
		{Name: "daemon:worker-operator", Category: capability.Worker, Trust: "cloud"},
	}, root)
	savedDiscover, savedRegistry := workerPluginDiscoverEnabled, DaemonCapabilityRegistry
	t.Cleanup(func() { workerPluginDiscoverEnabled, DaemonCapabilityRegistry = savedDiscover, savedRegistry })
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{discovered}, nil
	}
	DaemonCapabilityRegistry = capability.New()
	registry, manager, selected, err := loadWorkerPlugins(context.Background(), root, "")
	if err != nil {
		t.Fatalf("loadWorkerPlugins: %v", err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	candidate, ok := manager.GetPlugin("untrusted-owner")
	if !ok || candidate.State != plugin.StateActive {
		t.Fatalf("untrusted owner=%+v present=%t; want active after Reconcile", candidate, ok)
	}
	if owner, ok := manager.OwnerForComponent("daemon"); !ok || owner != "untrusted-owner" {
		t.Fatalf("reconciled owner=%q present=%t; want untrusted-owner", owner, ok)
	}
	assertCredentialBlocked(t, candidate)
	mode, err := resolveWorkerDaemonOwner(workerDaemonRouter(manager), root)
	if err != nil || mode.TrustedRemoteOperator || !daemonManifestHasRemoteWorkerCapability(candidate.Discovered.Manifest, registry) {
		t.Fatalf("owner mode=%+v error=%v; want untrusted remote declaration", mode, err)
	}
	credentialPresent := os.Getenv(workercred.EnvCredentialVariable) != ""
	if credentialPresent || selected.source != nil {
		t.Fatal("fixture must have no credential environment or selected credential")
	}
	leaser, reporter, lifecycle, scope, err := buildWorkerBackend(context.Background(), testWorkerBackendConfig(), root, "", true,
		testWorkerIdentity(t), manager, registry, selected, credentialPresent)
	want := "remote worker capability requires an active trusted daemon provider declaring daemon:worker-operator; refusing direct HTTP/local fallback"
	if err == nil || err.Error() != want || leaser != nil || reporter != nil || lifecycle != nil || scope != "" {
		t.Fatalf("untrusted remote declarer without credential = (%T, %T, %T, %q, %v); want fail-closed refusal %q", leaser, reporter, lifecycle, scope, err, want)
	}
}
