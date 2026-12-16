package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/auth"
	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/capability"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	workercred "wefthq.dev/weft/internal/worker"
	"wefthq.dev/weft/internal/worker/workerscope"
)

// registrationProbeBinary copies the shared, cached build of the root-scoped probe
// plugin into a private directory, because each test writes its own manifest and
// control files beside the binary.
func registrationProbeBinary(t *testing.T) string {
	t.Helper()
	shared := cliartifact.SharedArtifact(t, "./internal/cli/testdata/root_scoped_plugin", []string{"build"}, nil, nil)
	raw, err := os.ReadFile(shared) // #nosec G304 -- the shared artifact cache's own build output.
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "registration-probe")
	if err = os.WriteFile(binary, raw, 0700); err != nil { // #nosec G306 G703 -- an executable copy in t.TempDir.
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, binary).CombinedOutput(); err != nil {
		t.Fatalf("warm registration probe: %v\n%s", err, out)
	}
	manifest, err := os.ReadFile("testdata/root_scoped_plugin/plugin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err = writeRegistrationFixtureFile(filepath.Join(filepath.Dir(binary), "plugin.yaml"), manifest); err != nil {
		t.Fatal(err)
	}
	return binary
}

func writeRegistrationProbeControl(t *testing.T, binary string, fail bool, claims map[string]any) string {
	return writeRegistrationProbeControlWithMintScope(t, binary, fail, claims, "")
}

func writeRegistrationProbeControlWithMintScope(t *testing.T, binary string, fail bool, claims map[string]any, mintScope string) string {
	t.Helper()
	events := filepath.Join(filepath.Dir(binary), "events.jsonl")
	var deriveError any
	if fail {
		deriveError = "derive root credential failed with status 403"
	}
	raw, err := json.Marshal(map[string]any{"events_path": events, "derive_error": deriveError, "tenant_claims": claims, "mint_scope": mintScope})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(filepath.Dir(binary), "probe.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	return events
}
func registrationProbeManifest(t *testing.T, binary, root string) plugin.DiscoveredPlugin {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(binary), "plugin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := plugin.ParseManifest(raw)
	if err != nil {
		t.Fatal(err)
	}
	return plugin.DiscoveredPlugin{Source: plugin.SourceUser, Dir: filepath.Dir(binary), Env: map[string]string{"WEFT_PROJECT_ROOT": root}, Manifest: manifest}
}

func registrationProbeRouter(t *testing.T, binary, root string) (*plugin.ComponentRouter, func()) {
	t.Helper()
	pm := plugin.NewPluginManager()
	if err := pm.Load([]plugin.DiscoveredPlugin{registrationProbeManifest(t, binary, root)}); err != nil {
		t.Fatal(err)
	}
	if _, err := pm.Reconcile(coreplugin.ConfigSnapshot{}); err != nil {
		_ = pm.Close()
		t.Fatal(err)
	}
	return plugin.NewComponentRouter(pm), func() { _ = pm.Close() }
}
func readRegistrationProbeEvents(t *testing.T, path string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var event map[string]any
		if err = json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return events
}
func registrationProbeCalls(t *testing.T, path, method string) int {
	t.Helper()
	n := 0
	for _, event := range readRegistrationProbeEvents(t, path) {
		if event["method"] == method {
			n++
		}
	}
	return n
}
func clearRegistrationProbeEvents(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerRegister_RebindAvoidsRootDerivation(t *testing.T) {
	binary := registrationProbeBinary(t)
	f := newRegistrationFixture(t)
	f.writePin(f.a)
	events := writeRegistrationProbeControl(t, binary, true, map[string]any{"tenant_id": "test-scope"})
	base := workercred.Credential{WorkerID: f.id, AccessToken: "old-access", RefreshToken: "old-refresh", AccessTokenExpiry: time.Now().Add(time.Hour)}
	base.SetScope("test-scope")
	if err := workercred.NewFileCredentialSource(f.id).Save(base); err != nil {
		t.Fatal(err)
	}
	if _, err := workercred.WriteDefaultWorkerID(f.id); err != nil {
		t.Fatal(err)
	}
	// The older derive-only fixture also receives a valid refused response.
	refused, _ := json.Marshal(transport.Response{Error: &transport.ProtocolError{Code: "HANDLER_ERROR", Message: "derive root credential failed with status 403"}})
	if err := os.WriteFile(filepath.Join(f.b, "derive-response.json"), refused, 0600); err != nil {
		t.Fatal(err)
	}
	oldDiscover, oldRegistry := workerPluginDiscoverEnabled, DaemonCapabilityRegistry
	t.Cleanup(func() { workerPluginDiscoverEnabled = oldDiscover; DaemonCapabilityRegistry = oldRegistry })
	workerPluginDiscoverEnabled = func(root string, _ *config.Config, _ ...bool) ([]plugin.DiscoveredPlugin, error) {
		return []plugin.DiscoveredPlugin{registrationProbeManifest(t, binary, root)}, nil
	}
	DaemonCapabilityRegistry = capability.New()
	load := func() (workerCredentialSelection, error) {
		_, pm, selected, err := loadWorkerPlugins(context.Background(), f.b, "")
		if pm != nil {
			t.Cleanup(func() { _ = pm.Close() })
		}
		if err == nil {
			backend := &pluginWorkerBackend{router: workerDaemonRouter(pm)}
			if _, heartbeatErr := backend.Heartbeat(context.Background()); heartbeatErr != nil {
				return selected, heartbeatErr
			}
		}
		return selected, err
	}
	_, err := load()
	var drift *errProjectRootDrift
	if err == nil || !strings.Contains(err.Error(), "status 403") || !errors.As(err, &drift) {
		t.Fatalf("stale pin did not preserve drift and provider refusal: %v", err)
	}
	if registrationProbeCalls(t, events, daemonproto.MethodWorkerDeriveRootCredential) != 1 {
		t.Fatal("stdio probe did not record stale-pin derivation")
	}
	if registrationProbeCalls(t, events, daemonproto.MethodWorkerHeartbeat) != 0 {
		t.Fatal("refused derivation reached heartbeat")
	}
	writeRegistrationProbeControl(t, binary, false, map[string]any{"tenant_id": "test-scope"})
	clearRegistrationProbeEvents(t, events)
	child, err := load()
	if err != nil || !child.derived || child.credential.WorkerID != deriveRootScopedWorkerID(f.id, f.b) {
		t.Fatalf("valid child control: selected=%s derived=%v error=%v", child.credential.WorkerID, child.derived, err)
	}
	if registrationProbeCalls(t, events, daemonproto.MethodWorkerDeriveRootCredential) != 1 {
		t.Fatal("successful child did not derive exactly once")
	}
	clearRegistrationProbeEvents(t, events)
	cached, err := load()
	if err != nil || !cached.derived || registrationProbeCalls(t, events, daemonproto.MethodWorkerDeriveRootCredential) != 0 {
		t.Fatalf("cached-child control: %v", err)
	}
	f.pending(f.b)
	clearRegistrationProbeEvents(t, events)
	_, err = load()
	assertIncompleteRegistration(t, err, "pending registration selected cached child")
	if len(readRegistrationProbeEvents(t, events)) != 0 {
		t.Fatal("pending cached selection reached provider")
	}
	if err := workercred.NewFileCredentialSource(child.credential.WorkerID).Delete(); err != nil {
		t.Fatal(err)
	}
	childPin, _ := workerPinPathFn(child.credential.WorkerID)
	if err := os.Remove(childPin); err != nil {
		t.Fatal(err)
	}
	clearRegistrationProbeEvents(t, events)
	_, err = load()
	assertIncompleteRegistration(t, err, "pending registration reached root derivation")
	if len(readRegistrationProbeEvents(t, events)) != 0 {
		t.Fatal("pending fresh selection reached provider")
	}
	oldRouter := newOneShotDaemonRouter
	t.Cleanup(func() { newOneShotDaemonRouter = oldRouter })
	newOneShotDaemonRouter = func(root, _, _ string) (*plugin.ComponentRouter, func(), error) {
		router, close := registrationProbeRouter(t, binary, root)
		return router, close, nil
	}
	operatorRegisterWorker = routeOperatorRegisterWorker
	operatorMintCredential = routeOperatorMintCredential
	f.save = func(c workercred.Credential) error { return workercred.NewFileCredentialSource(c.WorkerID).Save(c) }
	clearRegistrationProbeEvents(t, events)
	if _, err := f.run(true); err != nil {
		t.Fatalf("stdio rebind: %v", err)
	}
	if registrationProbeCalls(t, events, daemonproto.MethodWorkerRegister) != 1 || registrationProbeCalls(t, events, daemonproto.MethodWorkerMintCredential) != 1 {
		t.Fatal("registration did not use actual operator stdio routes")
	}
	writeRegistrationProbeControl(t, binary, true, map[string]any{"tenant_id": "test-scope"})
	clearRegistrationProbeEvents(t, events)
	selected, err := load()
	if err != nil || selected.derived || selected.credential.WorkerID != f.id {
		t.Fatalf("fixed base selection: %s derived=%v error=%v", selected.credential.WorkerID, selected.derived, err)
	}
	if registrationProbeCalls(t, events, daemonproto.MethodWorkerDeriveRootCredential) != 0 || registrationProbeCalls(t, events, daemonproto.MethodWorkerHeartbeat) != 1 {
		t.Fatal("fixed matching root did not bypass derivation and validate heartbeat")
	}
}

func TestWorkerRegister_TenantSessionStdio(t *testing.T) {
	binary := registrationProbeBinary(t)
	realSource := newWorkerCredentialSource
	f := newRegistrationFixture(t)
	newWorkerCredentialSource = realSource
	oldRouter := newOneShotDaemonRouter
	t.Cleanup(func() { newOneShotDaemonRouter = oldRouter })
	newOneShotDaemonRouter = func(root, _, _ string) (*plugin.ComponentRouter, func(), error) {
		router, close := registrationProbeRouter(t, binary, root)
		return router, close, nil
	}
	operatorRegisterWorker = routeOperatorRegisterWorker
	operatorMintCredential = routeOperatorMintCredential
	oldAuth := newWorkerRegisterAuthClient
	t.Cleanup(func() { newWorkerRegisterAuthClient = oldAuth })
	newWorkerRegisterAuthClient = func(context.Context) (auth.Client, func(), error) {
		router, close := registrationProbeRouter(t, binary, f.b)
		return plugin.NewPluginAuthClient(router, "https://fixture.invalid"), close, nil
	}
	for _, tc := range []struct {
		name   string
		arg    string
		claims map[string]any
		want   string
	}{
		{"explicit", "test-scope", map[string]any{"tenant_id": "session-tenant"}, ""},
		{"single", "", map[string]any{"tenant_id": "test-scope"}, ""},
		{"missing", "", map[string]any{}, "--tenant is required"},
		{"multiple", "", map[string]any{"tenant_ids": []string{"scope-b", "scope-a"}}, "multiple tenants"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := writeRegistrationProbeControl(t, binary, true, tc.claims)
			clearRegistrationProbeEvents(t, events)
			cmd := &cobra.Command{}
			cmd.SetContext(context.Background())
			cmd.Flags().Bool("rebind-project-root", false, "")
			cmd.Flags().String("config", "", "")
			bindProcessProject(t)
			err := runWorkerRegister(cmd, tc.arg)
			if tc.want == "" {
				if err != nil {
					t.Fatalf("selected scope %q: %v", tc.arg, err)
				}
				assertScopedStdioRegistration(t, events)
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("scope selection: %v, want %s", err, tc.want)
			}
			if got := registrationProbeCalls(t, events, daemonproto.MethodWorkerRegister); got != 0 {
				t.Fatalf("worker_register calls on unresolved scope = %d, want 0", got)
			}
			if got := registrationProbeCalls(t, events, daemonproto.MethodWorkerMintCredential); got != 0 {
				t.Fatalf("worker_mint_credential calls on unresolved scope = %d, want 0", got)
			}
		})
	}
}

// TestWorkerRegister_ConflictingMintScopeRefusedBeforePersistence proves a
// successful mint whose returned scope disagrees with the selected scope is
// refused before any credential or pin write. The probe records both the
// register and mint requests so the test also witnesses that the same selected
// scope reached each.
func TestWorkerRegister_ConflictingMintScopeRefusedBeforePersistence(t *testing.T) {
	binary := registrationProbeBinary(t)
	realSource := newWorkerCredentialSource
	_ = newRegistrationFixture(t)
	newWorkerCredentialSource = realSource
	oldRouter := newOneShotDaemonRouter
	t.Cleanup(func() { newOneShotDaemonRouter = oldRouter })
	newOneShotDaemonRouter = func(root, _, _ string) (*plugin.ComponentRouter, func(), error) {
		router, close := registrationProbeRouter(t, binary, root)
		return router, close, nil
	}
	operatorRegisterWorker = routeOperatorRegisterWorker
	operatorMintCredential = routeOperatorMintCredential

	events := writeRegistrationProbeControlWithMintScope(t, binary, true, map[string]any{"tenant_id": "test-scope"}, "conflicting-scope")
	clearRegistrationProbeEvents(t, events)
	cmd := &cobra.Command{}
	cmd.SetContext(context.Background())
	cmd.Flags().Bool("rebind-project-root", false, "")
	cmd.Flags().String("config", "", "")
	bindProcessProject(t)
	err := runWorkerRegister(cmd, "test-scope")
	if err == nil || !strings.Contains(err.Error(), "scope does not match registration") {
		t.Fatalf("conflicting mint scope: %v", err)
	}
	if got := registrationProbeCalls(t, events, daemonproto.MethodWorkerRegister); got != 1 {
		t.Fatalf("worker_register calls = %d, want 1", got)
	}
	if got := registrationProbeCalls(t, events, daemonproto.MethodWorkerMintCredential); got != 1 {
		t.Fatalf("worker_mint_credential calls = %d, want 1", got)
	}
	scope := os.Getenv(workerscope.ScopeEnv)
	want := "weft-test-worker-" + scope
	if _, loadErr := workercred.NewFileCredentialSource(want).Load(); loadErr == nil {
		t.Fatal("conflicting mint scope persisted a worker credential")
	}
	if id, _ := workercred.ReadDefaultWorkerID(); id != "" {
		t.Fatalf("conflicting mint scope wrote default worker pointer %q", id)
	}
}

func TestWorkerRegistration_ProbeManifest(t *testing.T) {
	raw, err := os.ReadFile("testdata/root_scoped_plugin/plugin.yaml")
	if err != nil {
		t.Fatalf("registration probe package lacks a loadable manifest: %v", err)
	}
	manifest, err := plugin.ParseManifest(raw)
	if err != nil {
		t.Fatalf("registration probe manifest: %v", err)
	}
	if manifest.Name != "remote-worker" || manifest.Binary != "registration-probe" || !manifest.ConsumesCredentials || len(manifest.EnabledComponents()) != 2 {
		t.Fatalf("incomplete registration probe manifest: %+v", manifest)
	}
}

func assertScopedStdioRegistration(t *testing.T, events string) {
	t.Helper()
	scope := os.Getenv(workerscope.ScopeEnv)
	if !workerscope.ValidScope(scope) {
		t.Fatalf("invalid TestMain worker scope %q", scope)
	}
	want := "weft-test-worker-" + scope
	for _, method := range []string{daemonproto.MethodWorkerRegister, daemonproto.MethodWorkerMintCredential} {
		calls := 0
		for _, event := range readRegistrationProbeEvents(t, events) {
			if event["method"] != method {
				continue
			}
			calls++
			if event["worker_id"] != want {
				t.Fatalf("%s worker ID = %v, want %q", method, event["worker_id"], want)
			}
			if event["scope_id"] != "test-scope" {
				t.Fatalf("%s scope_id = %v, want %q", method, event["scope_id"], "test-scope")
			}
		}
		if calls != 1 {
			t.Fatalf("%s calls = %d, want 1", method, calls)
		}
	}
	saved, err := workercred.NewFileCredentialSource(want).Load()
	if err != nil || saved.WorkerID != want || saved.GetScope() != "test-scope" {
		t.Fatalf("saved worker ID = %q, tenant scope = %q, error = %v", saved.WorkerID, saved.GetScope(), err)
	}
	if got, err := workercred.ReadDefaultWorkerID(); err != nil || got != want {
		t.Fatalf("default worker ID = %q, error = %v, want %q", got, err, want)
	}
}
