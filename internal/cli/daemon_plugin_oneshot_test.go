package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

const oneShotOwnerFixture = "oneshot-owner"

func TestOneShotDaemonRouterReconcilesOwners(t *testing.T) {
	home, root := setupOneShotDaemonProject(t)
	installOneShotOwnerFixture(t, home, root, false)

	router, cleanup, err := newOneShotDaemonRouterImpl(root, "ownership regression", transport.MethodPing)
	if cleanup != nil {
		t.Cleanup(cleanup)
	}
	if err != nil {
		t.Fatalf("real one-shot daemon router must resolve all declared dependency owners: %v", err)
	}
	if router == nil || cleanup == nil {
		t.Fatal("successful router construction must return a router and cleanup")
	}
	if !router.IsPinned() || !router.HasDaemonProvider() {
		t.Fatal("real one-shot daemon router must have a pinned, active daemon provider")
	}
	owners := router.Manager().OwnershipSnapshot()
	for _, component := range []string{"daemon", "workspace", "resources"} {
		if owners[component] != oneShotOwnerFixture {
			t.Errorf("published %s owner = %q, want %q", component, owners[component], oneShotOwnerFixture)
		}
		binding := router.Binding(component)
		if binding.Owner != oneShotOwnerFixture {
			t.Errorf("pinned %s owner = %q, want %q", component, binding.Owner, oneShotOwnerFixture)
		}
		if err := binding.Validate(); err != nil {
			t.Errorf("%s binding must be active: %v", component, err)
		}
	}
}

func setupOneShotDaemonProject(t *testing.T) (string, string) {
	t.Helper()
	home, root := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	for _, key := range []string{
		"WEFT_RUNTIME_DIR", "WEFT_PROJECT_ROOT", "WEFT_DB", "WEFT_WORKSPACE",
		"WEFT_PLUGIN_CONFIG", "WEFT_API_URL", "WEFT_WORKER_API_URL",
		"WEFT_WORKER_CREDENTIAL", "WEFT_API_TOKEN", "WEFT_AUTH_TOKEN",
		"WEFT_REFRESH_TOKEN", "WEFT_API_KEY", "WEFT_TENANT_ID", "WEFT_AUTH_TOKEN_PATH",
	} {
		t.Setenv(key, "")
	}
	t.Chdir(root)
	initializeStoreLoaderRoot(t, root)
	return home, root
}

// installOneShotOwnerFixture accepts a variadic consumesCredentials so the
// existing no-argument callers keep defaulting to false without forcing edits
// in sibling test files; callers that exercise credential consumers pass true.
func installOneShotOwnerFixture(t *testing.T, home, root string, consumesCredentials ...bool) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, ".weft", "plugins", oneShotOwnerFixture)
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	script := filepath.Join(dir, "run")
	body := "#!/bin/sh\nexec " + strconv.Quote(binary) + " -test.run=^TestOneShotDaemonOwnerChild$ -- oneshot-owner-child\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil { // #nosec G703 -- Executable wrapper is inside the parent's temporary fixture directory.
		t.Fatal(err)
	}
	credentialDeclaration := ""
	if len(consumesCredentials) > 0 && consumesCredentials[0] {
		credentialDeclaration = "consumes_credentials: true\n"
	}
	manifest := fmt.Sprintf("name: %s\nversion: 1.0.0\ntransport: stdio\n%s"+"binary: %s\ncomponents:\n  daemon:\n    enabled: true\n    capabilities:\n      - name: daemon:worker-operator\n        category: worker\n        trust: cloud\n  workspace:\n    enabled: true\n  resources:\n    enabled: true\nconfig_keys:\n  - name: fixture.endpoint\n    type: string\n    description: Fixture endpoint\n  - name: fixture.unset\n    type: string\n    description: Unset fixture value\n", oneShotOwnerFixture, credentialDeclaration, script)
	if err := os.WriteFile(filepath.Join(dir, "plugin.yaml"), []byte(manifest), 0600); err != nil { // #nosec G703 -- Manifest is inside the parent's temporary fixture directory.
		t.Fatal(err)
	}

	// Isolate the real startup path from unrelated providers without requiring
	// their binaries or naming any distribution-specific plugin in this fixture.
	discovered, err := plugin.DiscoverEnabled(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var disabled []string
	found := false
	for _, dp := range discovered {
		if dp.Manifest.Name == oneShotOwnerFixture {
			found = true
		} else {
			disabled = append(disabled, dp.Manifest.Name)
		}
	}
	if !found {
		t.Fatal("real discovery did not find the stdio owner fixture")
	}
	config, err := json.Marshal(map[string]any{"plugins_disabled": disabled})
	if err != nil {
		t.Fatal(err)
	}
	projectDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(projectDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "config.json"), config, 0600); err != nil { // #nosec G703 -- Config is inside the parent's temporary project directory.
		t.Fatal(err)
	}
}

// TestOneShotDaemonOwnerChild follows the existing self-executable stdio fixture
// pattern. The child exits explicitly so testing output cannot enter the wire.
func TestOneShotDaemonOwnerChild(t *testing.T) {
	if len(os.Args) == 0 || os.Args[len(os.Args)-1] != "oneshot-owner-child" {
		return
	}
	if err := serveOneShotDaemonOwner(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func serveOneShotDaemonOwner() error {
	if err := recordOneShotSnapshot(); err != nil {
		return err
	}
	reader, writer := transport.NewReader(os.Stdin), transport.NewWriter(os.Stdout)
	for {
		frame, err := reader.ReadFrame()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		kind, err := reader.PeekType(frame)
		if err != nil {
			return err
		}
		switch kind {
		case transport.TypeInit:
			err = writer.WriteFrame(transport.InitResponse{
				Type: transport.TypeInitResponse, Name: oneShotOwnerFixture, Version: "1.0.0",
				ProtocolVersion: transport.ProtocolVersion, Components: []string{"daemon", "workspace", "resources"},
			})
		case transport.TypeShutdown:
			return nil
		case transport.TypeRequest:
			var request transport.Request
			if err := json.Unmarshal(frame, &request); err != nil {
				return err
			}
			result, resultErr := oneShotFixtureResult(request)
			if resultErr != nil {
				return resultErr
			}
			err = writer.WriteFrame(transport.Response{Type: transport.TypeResponse, RequestID: request.RequestID, Result: result})
		default:
			return fmt.Errorf("unexpected fixture frame %q", kind)
		}
		if err != nil {
			return err
		}
	}
}

const oneShotWorkerID = "fixture-worker"
const oneShotScopeID = "fixture-scope"

func oneShotFixtureCredential(prefix string) workercred.Credential {
	credential := workercred.Credential{
		WorkerID: oneShotWorkerID, AccessToken: prefix + "-access", RefreshToken: prefix + "-refresh",
		AccessTokenExpiry: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC),
	}
	credential.SetScope(oneShotScopeID)
	return credential
}

func oneShotFixtureResult(request transport.Request) (json.RawMessage, error) {
	if request.Method == "fixture.credentials" {
		return json.Marshal(daemonFixtureCredentialEnvironment())
	}
	if request.Method == transport.MethodPing {
		return json.Marshal(transport.NewPingResponse(time.Now()))
	}
	if err := recordOneShotRequest(request); err != nil {
		return nil, err
	}
	var result any
	switch request.Method {
	case daemonproto.MethodWorkerRegister:
		params, err := daemonproto.DecodeWorkerRegisterParams(request.Params)
		if err != nil {
			return nil, err
		}
		result = coreworker.RegisterResponse{Accepted: true, WorkerID: params.Identity.WorkerID}
	case daemonproto.MethodWorkerMintCredential:
		result = daemonproto.WorkerMintCredentialResult{Credential: oneShotFixtureCredential("minted")}
	case daemonproto.MethodWorkerRefreshStored:
		result = daemonproto.WorkerRefreshStoredResult{Credential: oneShotFixtureCredential("rotated")}
	case daemonproto.MethodWorkerRevokeCredential:
		result = map[string]any{}
	case daemonproto.MethodWorkerList:
		lastSeen := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		result = daemonproto.WorkerListResult{Workers: []daemonproto.WorkerListItem{{WorkerID: oneShotWorkerID, ScopeID: oneShotScopeID, LastSeen: &lastSeen}}}
	default:
		return nil, fmt.Errorf("unexpected fixture method %s.%s", request.Component, request.Method)
	}
	return json.Marshal(result)
}

func recordOneShotRequest(request transport.Request) error {
	path := filepath.Join(os.Getenv("WEFT_PROJECT_ROOT"), "oneshot-requests.jsonl")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600) // #nosec G703 -- Parent supplies the isolated temporary project root.
	if err != nil {
		return err
	}
	encodeErr := json.NewEncoder(file).Encode(request)
	closeErr := file.Close()
	if encodeErr != nil {
		return encodeErr
	}
	return closeErr
}

func recordOneShotSnapshot() error {
	path := filepath.Join(os.Getenv("WEFT_PROJECT_ROOT"), "oneshot-snapshot.json")
	// Only the neutral config snapshot is observed; operator credentials are not recorded.
	if err := os.WriteFile(path, []byte(os.Getenv("WEFT_PLUGIN_CONFIG")), 0600); err != nil { // #nosec G703 -- Parent supplies the isolated temporary project root.
		return err
	}
	// Record only presence booleans for the credential keys under test; never the values.
	presence := map[string]bool{
		"WEFT_API_TOKEN": os.Getenv("WEFT_API_TOKEN") != "",
		"WEFT_TENANT_ID": os.Getenv("WEFT_TENANT_ID") != "",
	}
	data, err := json.Marshal(presence)
	if err != nil {
		return err
	}
	envPath := filepath.Join(os.Getenv("WEFT_PROJECT_ROOT"), "oneshot-env.json")
	return os.WriteFile(envPath, data, 0600) // #nosec G703 -- Observation belongs to this test's temporary project.
}

func TestOneShotDaemonOperatorCommandsResolveWithDependencyOwners(t *testing.T) {
	for _, family := range []string{"register", "mint", "revoke", "refresh-stored", "list"} {
		t.Run(family, func(t *testing.T) {
			home, root := setupOneShotDaemonProject(t)
			installOneShotOwnerFixture(t, home, root, false)
			ctx := context.Background()
			var method string
			var params any
			bindProcessProject(t)
			switch family {
			case "register":
				identity := coreworker.WorkerIdentity{WorkerID: oneShotWorkerID, Engines: []string{"fixture-engine"}, MaxParallel: 2, Labels: map[string]string{coreworker.ProjectRootLabel: root}}
				workerID, err := routeOperatorRegisterWorker(ctx, identity, oneShotScopeID)
				if err != nil || workerID != identity.WorkerID {
					t.Fatalf("register worker=%q: %v", workerID, err)
				}
				method, params = daemonproto.MethodWorkerRegister, daemonproto.WorkerRegisterParams{Identity: identity, ScopeID: oneShotScopeID}
			case "mint":
				credential, err := routeOperatorMintCredential(ctx, oneShotWorkerID, oneShotScopeID)
				assertOneShotCredential(t, credential, "minted", err)
				method, params = daemonproto.MethodWorkerMintCredential, daemonproto.WorkerMintCredentialParams{WorkerID: oneShotWorkerID, ScopeID: oneShotScopeID}
			case "revoke":
				if err := routeOperatorRevokeCredential(ctx, oneShotWorkerID); err != nil {
					t.Fatal(err)
				}
				method, params = daemonproto.MethodWorkerRevokeCredential, daemonproto.WorkerRevokeCredentialParams{WorkerID: oneShotWorkerID}
			case "refresh-stored":
				stored := oneShotFixtureCredential("stored")
				credential, err := routeOperatorRefreshStoredCredential(ctx, stored)
				assertOneShotCredential(t, credential, "rotated", err)
				method, params = daemonproto.MethodWorkerRefreshStored, daemonproto.WorkerRefreshStoredParams{WorkerID: stored.WorkerID, RefreshToken: stored.RefreshToken, ScopeID: stored.GetScope()}
			case "list":
				workers, err := routeOperatorListWorkers(ctx)
				if err != nil || len(workers) != 1 {
					t.Fatalf("list workers=%v: %v", workers, err)
				}
				w := workers[0]
				if w.WorkerID != oneShotWorkerID || w.ScopeID != oneShotScopeID || w.LastSeen == nil || !w.LastSeen.Equal(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)) {
					t.Fatalf("unexpected listed worker: %+v", w)
				}
				method = daemonproto.MethodWorkerList
			}
			assertOneShotRequest(t, root, method, params)
		})
	}
}

func assertOneShotCredential(t *testing.T, got workercred.Credential, prefix string, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	if want := oneShotFixtureCredential(prefix); !reflect.DeepEqual(got, want) {
		t.Fatalf("credential=%+v, want %+v", got, want)
	}
}

func assertOneShotRequest(t *testing.T, root, method string, params any) {
	t.Helper()
	file, err := os.Open(filepath.Join(root, "oneshot-requests.jsonl")) // #nosec G703 -- Request log belongs to this test's temporary project.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	decoder := json.NewDecoder(file)
	var request transport.Request
	if err := decoder.Decode(&request); err != nil {
		t.Fatal(err)
	}
	var extra transport.Request
	if err := decoder.Decode(&extra); err != io.EOF {
		t.Fatalf("expected exactly one non-ping request, extra=%+v error=%v", extra, err)
	}
	if request.Component != daemonproto.ComponentDaemon || request.Method != method {
		t.Fatalf("request=%s.%s, want daemon.%s", request.Component, request.Method, method)
	}
	wantJSON, err := json.Marshal(params)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if len(request.Params) != 0 {
		if err := json.Unmarshal(request.Params, &got); err != nil {
			t.Fatal(err)
		}
	}
	if err := json.Unmarshal(wantJSON, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("params=%v, want %v", got, want)
	}
}

func TestOneShotDaemonRouterBundledLocalUnchanged(t *testing.T) {
	_, root := setupOneShotDaemonProject(t)
	discovered, err := plugin.DiscoverEnabled(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	var owner string
	for _, dp := range discovered {
		if c := dp.Manifest.Components.Get(daemonproto.ComponentDaemon); dp.Source == plugin.SourceBundled && c != nil && c.Enabled {
			owner = dp.Manifest.Name
		}
	}
	if owner == "" {
		t.Fatal("bundled daemon binary prerequisite missing; stage and build before running this test")
	}
	router, cleanup, err := newOneShotDaemonRouterImpl(root, "bundled local", daemonproto.MethodWorkerLiveness)
	if cleanup != nil {
		t.Cleanup(cleanup)
	}
	if err != nil {
		t.Fatal(err)
	}
	if router == nil || !router.IsPinned() || !router.HasDaemonProvider() || router.Binding("daemon").Owner != owner {
		t.Fatalf("bundled daemon owner must be active and pinned: %v", router)
	}
	for _, component := range []string{"workspace", "resources"} {
		binding := router.Binding(component)
		if binding.Owner != "" || binding.Validate() != nil {
			t.Fatalf("bundled-only %s binding must be absent and valid: %+v", component, binding)
		}
	}
	var out daemonproto.WorkerLivenessResult
	if err := routeDaemonMethod(context.Background(), router, "local read", daemonproto.MethodWorkerLiveness, daemonproto.WorkerLivenessParams{ProjectRoot: root}, &out, func(err error) error { return err }); err != nil {
		t.Fatal(err)
	}
	if out.ProjectRoot != root || out.Found {
		t.Fatalf("fresh project liveness=%+v", out)
	}
}

func TestOneShotDaemonRouterForwardsConfigSnapshot(t *testing.T) {
	home, root := setupOneShotDaemonProject(t)
	installOneShotOwnerFixture(t, home, root, false)
	path := filepath.Join(root, ".weft", "config.json")
	data, err := os.ReadFile(path) // #nosec G703 -- Config belongs to this test's temporary project.
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg["fixture.endpoint"] = "project-value"
	data, err = json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil { // #nosec G703 -- Config belongs to this test's temporary project.
		t.Fatal(err)
	}
	t.Setenv("WEFT_API_URL", "https://fixture.invalid")
	_, cleanup, err := newOneShotDaemonRouterImpl(root, "snapshot", transport.MethodPing)
	if cleanup != nil {
		t.Cleanup(cleanup)
	}
	if err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(filepath.Join(root, "oneshot-snapshot.json")) // #nosec G703 -- Observation belongs to this test's temporary project.
	if err != nil {
		t.Fatal(err)
	}
	var snapshot coreplugin.ConfigSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.String("fixture.endpoint") != "project-value" || snapshot.String("auth.api_url") != "https://fixture.invalid" || snapshot.Has("fixture.unset") {
		t.Fatalf("unexpected child snapshot: %s", data)
	}
}

// TestOneShotDaemonRouterAttachesCredentialEnvironment verifies the one-shot
// daemon route uses the shared plugin environment contract: a plugin that
// declares consumes_credentials receives the operator's WEFT_API_TOKEN and
// WEFT_TENANT_ID, while a plugin that does not must not see them.
func TestOneShotDaemonRouterAttachesCredentialEnvironment(t *testing.T) {
	for _, tc := range []struct {
		name       string
		consumes   bool
		wantToken  bool
		wantTenant bool
	}{
		{name: "consumer", consumes: true, wantToken: true, wantTenant: true},
		{name: "non_consumer", consumes: false, wantToken: false, wantTenant: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, root := setupOneShotDaemonProject(t)
			installOneShotOwnerFixture(t, home, root, tc.consumes)
			t.Setenv("WEFT_API_TOKEN", "fixture-token")
			t.Setenv("WEFT_TENANT_ID", "fixture-tenant")
			_, cleanup, err := newOneShotDaemonRouterImpl(root, "credentials", transport.MethodPing)
			if cleanup != nil {
				t.Cleanup(cleanup)
			}
			if err != nil {
				t.Fatal(err)
			}
			assertOneShotCredentialEnvironment(t, root, tc.wantToken, tc.wantTenant)
		})
	}
}

func assertOneShotCredentialEnvironment(t *testing.T, root string, wantToken, wantTenant bool) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "oneshot-env.json")) // #nosec G703 -- Observation belongs to this test's temporary project.
	if err != nil {
		t.Fatal(err)
	}
	var observed map[string]bool
	if err := json.Unmarshal(data, &observed); err != nil {
		t.Fatal(err)
	}
	if observed["WEFT_API_TOKEN"] != wantToken || observed["WEFT_TENANT_ID"] != wantTenant {
		t.Fatalf("child credential presence=%v, want WEFT_API_TOKEN=%v WEFT_TENANT_ID=%v", observed, wantToken, wantTenant)
	}
}
