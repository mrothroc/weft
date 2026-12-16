package cli

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

// These tests exercise the REAL host operator-stdio route functions
// (routeOperatorRegisterWorker / routeOperatorMintCredential /
// routeOperatorRevokeCredential / routeOperatorListWorkers in
// daemon_worker_operator.go) end-to-end against a fake daemon plugin, rather
// than stubbing the operator* function vars (worker_test.go stubs those to test
// the CLI command wrappers). Here we install a fake daemon provider whose
// Transport captures the method + raw params actually routed over the "daemon"
// component, then assert each route function dispatches the expected worker_*
// method with the expected params and decodes the canned plugin result.
//
// The seam is newOneShotDaemonRouter (a package var in daemon_plugin_oneshot.go):
// production wiring discovers + loads plugins; tests swap it for a router backed
// by a hand-inserted ManagedPlugin so the route functions run their real
// routeDaemonMethod marshal/dispatch/decode path without spawning a subprocess.

// capturedDaemonRequest records one request routed to the fake daemon plugin.
type capturedDaemonRequest struct {
	component string
	method    string
	params    json.RawMessage
}

// fakeDaemonTransport implements plugin.Transport. Send records the request and
// returns the canned response keyed by the request method, mirroring what the
// cloud daemon plugin's bridge_daemon_worker.go handlers would return.
type fakeDaemonTransport struct {
	mu        sync.Mutex
	captured  []capturedDaemonRequest
	responses map[string]json.RawMessage
}

func (f *fakeDaemonTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	f.mu.Lock()
	f.captured = append(f.captured, capturedDaemonRequest{
		component: req.Component,
		method:    req.Method,
		params:    append(json.RawMessage(nil), req.Params...),
	})
	result := f.responses[req.Method]
	f.mu.Unlock()
	return &plugin.Response{
		Type:      plugin.TypeResponse,
		Result:    result,
		RequestID: req.RequestID,
	}, nil
}

func (f *fakeDaemonTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (f *fakeDaemonTransport) Close() error { return nil }

// withFakeDaemonRouter swaps newOneShotDaemonRouter for one backed by a fake
// daemon plugin transport. It returns the transport so the test can assert what
// the route functions actually sent. The fake plugin is inserted directly via
// InsertTestPlugin and marked active for the daemon component, so the router's
// findProvider fallback scan selects it (no Reconcile / no subprocess).
func withFakeDaemonRouter(t *testing.T, responses map[string]json.RawMessage) *fakeDaemonTransport {
	t.Helper()
	transport := &fakeDaemonTransport{responses: responses}

	orig := newOneShotDaemonRouter
	t.Cleanup(func() { newOneShotDaemonRouter = orig })

	newOneShotDaemonRouter = func(_, _, _ string) (*plugin.ComponentRouter, func(), error) {
		pm := plugin.NewPluginManager()
		pm.InsertTestPlugin("fake-daemon", &plugin.ManagedPlugin{
			Discovered: plugin.DiscoveredPlugin{
				Manifest: &plugin.Manifest{Name: "fake-daemon"},
				Source:   plugin.SourceUser,
			},
			Transport:   transport,
			State:       plugin.StateActive,
			ActiveComps: map[string]bool{daemonproto.ComponentDaemon: true},
		})
		return plugin.NewComponentRouter(pm), func() { _ = pm.Close() }, nil
	}
	return transport
}

// assertSingleDaemonRequest asserts exactly one request was routed and that it
// targeted the daemon component with the expected method. It returns the raw
// params for method-specific assertions.
func assertSingleDaemonRequest(t *testing.T, transport *fakeDaemonTransport, wantMethod string) json.RawMessage {
	t.Helper()
	transport.mu.Lock()
	defer transport.mu.Unlock()
	if len(transport.captured) != 1 {
		t.Fatalf("routed %d requests, want exactly 1", len(transport.captured))
	}
	got := transport.captured[0]
	if got.component != daemonproto.ComponentDaemon {
		t.Fatalf("routed component = %q, want %q", got.component, daemonproto.ComponentDaemon)
	}
	if got.method != wantMethod {
		t.Fatalf("routed method = %q, want %q", got.method, wantMethod)
	}
	return got.params
}

func TestRouteOperatorRegisterWorker_RoutesWorkerRegister(t *testing.T) {
	registerResult, err := json.Marshal(coreworker.RegisterResponse{
		WorkerID: "worker-xyz",
		Accepted: true,
	})
	if err != nil {
		t.Fatalf("marshal register result: %v", err)
	}
	transport := withFakeDaemonRouter(t, map[string]json.RawMessage{
		daemonproto.MethodWorkerRegister: registerResult,
	})

	identity := coreworker.WorkerIdentity{
		WorkerID:    "worker-xyz",
		Engines:     []string{"codex"},
		MaxParallel: 4,
		Version:     "test-version",
		Labels:      map[string]string{coreworker.ProjectRootLabel: "/tmp/project"},
	}

	workerID, err := routeOperatorRegisterWorker(context.Background(), identity, "scope-abc")
	if err != nil {
		t.Fatalf("routeOperatorRegisterWorker: %v", err)
	}
	if workerID != "worker-xyz" {
		t.Fatalf("workerID = %q, want worker-xyz", workerID)
	}

	params := assertSingleDaemonRequest(t, transport, daemonproto.MethodWorkerRegister)
	var got daemonproto.WorkerRegisterParams
	if err := json.Unmarshal(params, &got); err != nil {
		t.Fatalf("decode worker_register params: %v", err)
	}
	if got.ScopeID != "scope-abc" {
		t.Fatalf("register params scope_id = %q, want scope-abc", got.ScopeID)
	}
	if got.Identity.WorkerID != "worker-xyz" {
		t.Fatalf("identity.worker_id = %q, want worker-xyz", got.Identity.WorkerID)
	}
	if len(got.Identity.Engines) != 1 || got.Identity.Engines[0] != "codex" {
		t.Fatalf("identity.engines = %v, want [codex]", got.Identity.Engines)
	}
	if got.Identity.Version != "test-version" {
		t.Fatalf("identity.version = %q, want test-version", got.Identity.Version)
	}
	if got.Identity.MaxParallel != 4 {
		t.Fatalf("identity.max_parallel = %d, want 4", got.Identity.MaxParallel)
	}
	if got.Identity.Labels[coreworker.ProjectRootLabel] != "/tmp/project" {
		t.Fatalf("identity.labels[%q] = %q, want /tmp/project", coreworker.ProjectRootLabel, got.Identity.Labels[coreworker.ProjectRootLabel])
	}
}

func TestRouteOperatorMintCredential_RoutesWorkerMintCredential(t *testing.T) {
	mintResult, err := json.Marshal(map[string]any{
		"credential": map[string]any{
			"access_token":        "minted-access",
			"access_token_expiry": time.Now().Add(10 * time.Minute),
			"refresh_token":       "minted-refresh",
			"worker_id":           "worker-xyz",
			"scope_id":            "tenant-abc",
		},
	})
	if err != nil {
		t.Fatalf("marshal mint result: %v", err)
	}
	transport := withFakeDaemonRouter(t, map[string]json.RawMessage{
		daemonproto.MethodWorkerMintCredential: mintResult,
	})

	credential, err := routeOperatorMintCredential(context.Background(), "worker-xyz", "tenant-abc")
	if err != nil {
		t.Fatalf("routeOperatorMintCredential: %v", err)
	}
	if credential.AccessToken != "minted-access" {
		t.Fatalf("credential.access_token = %q, want minted-access", credential.AccessToken)
	}
	if credential.RefreshToken != "minted-refresh" {
		t.Fatalf("credential.refresh_token = %q, want minted-refresh", credential.RefreshToken)
	}
	if credential.WorkerID != "worker-xyz" {
		t.Fatalf("credential.worker_id = %q, want worker-xyz", credential.WorkerID)
	}
	if credential.GetScope() != "tenant-abc" {
		t.Fatalf("credential.tenant_id = %q, want tenant-abc", credential.GetScope())
	}

	params := assertSingleDaemonRequest(t, transport, daemonproto.MethodWorkerMintCredential)
	var got daemonproto.WorkerMintCredentialParams
	if err := json.Unmarshal(params, &got); err != nil {
		t.Fatalf("decode worker_mint_credential params: %v", err)
	}
	if got.WorkerID != "worker-xyz" {
		t.Fatalf("mint params worker_id = %q, want worker-xyz", got.WorkerID)
	}
	if got.ScopeID != "tenant-abc" {
		t.Fatalf("mint params scope_id = %q, want tenant-abc", got.ScopeID)
	}
}

func TestRouteOperatorRevokeCredential_RoutesWorkerRevokeCredential(t *testing.T) {
	transport := withFakeDaemonRouter(t, map[string]json.RawMessage{
		// revoke returns no result body; the route function passes out=nil.
		daemonproto.MethodWorkerRevokeCredential: nil,
	})

	if err := routeOperatorRevokeCredential(context.Background(), "worker-xyz"); err != nil {
		t.Fatalf("routeOperatorRevokeCredential: %v", err)
	}

	params := assertSingleDaemonRequest(t, transport, daemonproto.MethodWorkerRevokeCredential)
	var got daemonproto.WorkerRevokeCredentialParams
	if err := json.Unmarshal(params, &got); err != nil {
		t.Fatalf("decode worker_revoke_credential params: %v", err)
	}
	if got.WorkerID != "worker-xyz" {
		t.Fatalf("revoke params worker_id = %q, want worker-xyz", got.WorkerID)
	}
}

func TestRouteOperatorListWorkers_RoutesWorkerList(t *testing.T) {
	lastSeen := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	listResult, err := json.Marshal(daemonproto.WorkerListResult{
		Workers: []daemonproto.WorkerListItem{{
			WorkerID: "worker-xyz",
			ScopeID:  "tenant-abc",
			LastSeen: &lastSeen,
			Revoked:  false,
		}},
	})
	if err != nil {
		t.Fatalf("marshal list result: %v", err)
	}
	transport := withFakeDaemonRouter(t, map[string]json.RawMessage{
		daemonproto.MethodWorkerList: listResult,
	})

	workers, err := routeOperatorListWorkers(context.Background())
	if err != nil {
		t.Fatalf("routeOperatorListWorkers: %v", err)
	}
	if len(workers) != 1 {
		t.Fatalf("listed %d workers, want 1", len(workers))
	}
	if workers[0].WorkerID != "worker-xyz" {
		t.Fatalf("worker_id = %q, want worker-xyz", workers[0].WorkerID)
	}
	if workers[0].ScopeID != "tenant-abc" {
		t.Fatalf("scope_id = %q, want tenant-abc", workers[0].ScopeID)
	}

	// worker_list carries no params (the route function passes params=nil).
	params := assertSingleDaemonRequest(t, transport, daemonproto.MethodWorkerList)
	if len(params) != 0 && string(params) != "null" {
		t.Fatalf("worker_list params = %s, want empty/null", string(params))
	}
}

func TestRouteOperatorRefreshStoredCredential_RoutesWorkerRefreshStored(t *testing.T) {
	refreshResult, err := json.Marshal(map[string]any{
		"credential": map[string]any{
			"access_token":        "rotated-access",
			"access_token_expiry": time.Now().Add(15 * time.Minute),
			"refresh_token":       "rotated-refresh",
			"worker_id":           "worker-xyz",
			"scope_id":            "tenant-abc",
		},
	})
	if err != nil {
		t.Fatalf("marshal refresh result: %v", err)
	}
	transport := withFakeDaemonRouter(t, map[string]json.RawMessage{
		daemonproto.MethodWorkerRefreshStored: refreshResult,
	})

	stored := workercred.Credential{
		AccessToken:  "old-access",
		RefreshToken: "old-refresh",
		WorkerID:     "worker-xyz",
	}
	stored.SetScope("tenant-abc")

	rotated, err := routeOperatorRefreshStoredCredential(context.Background(), stored)
	if err != nil {
		t.Fatalf("routeOperatorRefreshStoredCredential: %v", err)
	}
	if rotated.AccessToken != "rotated-access" {
		t.Fatalf("rotated.access_token = %q, want rotated-access", rotated.AccessToken)
	}
	if rotated.RefreshToken != "rotated-refresh" {
		t.Fatalf("rotated.refresh_token = %q, want rotated-refresh", rotated.RefreshToken)
	}
	if rotated.WorkerID != "worker-xyz" {
		t.Fatalf("rotated.worker_id = %q, want worker-xyz", rotated.WorkerID)
	}
	if rotated.GetScope() != "tenant-abc" {
		t.Fatalf("rotated.tenant_id = %q, want tenant-abc", rotated.GetScope())
	}

	// The route function passes the STORED credential's identity material as
	// the worker_refresh_stored request: worker_id + refresh_token + scope_id.
	params := assertSingleDaemonRequest(t, transport, daemonproto.MethodWorkerRefreshStored)
	var got daemonproto.WorkerRefreshStoredParams
	if err := json.Unmarshal(params, &got); err != nil {
		t.Fatalf("decode worker_refresh_stored params: %v", err)
	}
	if got.WorkerID != "worker-xyz" {
		t.Fatalf("refresh params worker_id = %q, want worker-xyz", got.WorkerID)
	}
	if got.RefreshToken != "old-refresh" {
		t.Fatalf("refresh params refresh_token = %q, want old-refresh (stored token)", got.RefreshToken)
	}
	if got.ScopeID != "tenant-abc" {
		t.Fatalf("refresh params scope_id = %q, want tenant-abc", got.ScopeID)
	}
}

func TestMapPluginOperatorWorkerErrorProtocolRefusal(t *testing.T) {
	wire := &plugin.ProtocolError{
		Code:    "FORBIDDEN",
		Message: "registration refused",
		Details: map[string]any{"next_action": "retry after recovery"},
	}

	err := mapPluginOperatorWorkerError(daemonproto.MethodWorkerRegister)(wire)
	t.Run("message", func(t *testing.T) {
		const want = "worker_register failed [FORBIDDEN]: registration refused"
		if err == nil || err.Error() != want {
			t.Fatalf("error = %q, want %q", err, want)
		}
	})
	t.Run("code_and_details", func(t *testing.T) {
		var refusal *plugin.ProtocolError
		if !errors.As(err, &refusal) {
			t.Fatalf("errors.As(*ProtocolError) = false for %v", err)
		}
		if refusal.Code != "FORBIDDEN" || refusal.Details["next_action"] != "retry after recovery" {
			t.Errorf("code = %q, next_action = %v", refusal.Code, refusal.Details["next_action"])
		}
	})
}
