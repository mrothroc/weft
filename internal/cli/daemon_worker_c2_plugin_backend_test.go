package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	workercred "wefthq.dev/weft/internal/worker"
)

type notRegisteredMockTransport struct {
	rotatedCredential workercred.Credential
	leaseCalls        atomic.Int32
	refreshCalls      atomic.Int32
	refreshed         atomic.Bool
}

func (m *notRegisteredMockTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	switch req.Method {
	case public.MethodWorkerLease:
		if m.leaseCalls.Add(1) == 1 {
			return &plugin.Response{
				Type:      plugin.TypeResponse,
				RequestID: req.RequestID,
				Error: &plugin.ProtocolError{
					Code:    daemonproto.CodeNotRegistered,
					Message: "worker credential expired",
				},
			}, nil
		}
		if !m.refreshed.Load() {
			return nil, fmt.Errorf("worker_lease retried before worker_refresh completed")
		}
		selection, err := public.DecodeWorkerLeaseParamsForRecovery(req.Params)
		if err != nil {
			return nil, err
		}
		result, err := json.Marshal(public.WorkerLeaseResult{ProcessDrainVersion: selection.ProcessDrainVersion, ProcessHost: selection.ProcessHost,
			RunContractVersion: 1, Run: wireRun("lease-after-not-registered"), LeaseGeneration: "grant",
			LeaseToken:   "lease-after-not-registered",
			TaskID:       "task-after-not-registered",
			TaskSpec:     json.RawMessage(`{"name":"after not registered refresh"}`),
			LeaseTimeout: time.Minute,
		})
		if err != nil {
			return nil, err
		}
		return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: result}, nil
	case daemonproto.MethodWorkerRefresh:
		m.refreshCalls.Add(1)
		m.refreshed.Store(true)
		result, err := json.Marshal(daemonproto.WorkerRefreshResult{Credential: m.rotatedCredential})
		if err != nil {
			return nil, err
		}
		return &plugin.Response{Type: plugin.TypeResponse, RequestID: req.RequestID, Result: result}, nil
	default:
		return nil, fmt.Errorf("unexpected plugin method %s", req.Method)
	}
}

func (m *notRegisteredMockTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (m *notRegisteredMockTransport) Close() error { return nil }

func TestPluginWorkerCredentialBackend_RefreshesOnceOnConcurrentUnauthorizedAndPersistsCredential(t *testing.T) {
	withProcessRecoveryFakeIdentity(t)
	oldCredential := workercred.Credential{
		AccessToken:       "old.worker.jwt",
		AccessTokenExpiry: time.Now().Add(time.Hour),
		RefreshToken:      "old-refresh",
		WorkerID:          "worker-refresh-plugin",
		Attributes:        map[string]string{"tenant_id": "tenant-refresh"},
	}
	rotatedCredential := workercred.Credential{
		AccessToken:       "new.worker.jwt",
		AccessTokenExpiry: time.Now().Add(2 * time.Hour),
		RefreshToken:      "new-refresh",
		WorkerID:          "worker-refresh-plugin",
		Attributes:        map[string]string{"tenant_id": "tenant-refresh"},
	}
	source := &memoryWorkerCredentialSource{credential: oldCredential}

	var (
		leaseCalls   atomic.Int32
		refreshCalls atomic.Int32
		refreshed    atomic.Bool
		refreshOnce  sync.Once
	)
	refreshStarted := make(chan struct{})
	releaseRefresh := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/daemon/" + public.MethodWorkerLease:
			leaseCalls.Add(1)
			if !refreshed.Load() {
				http.Error(w, "worker credential expired", http.StatusUnauthorized)
				return
			}
			selection := fixtureWorkerLeaseSelection(t, r.Body)
			writeJSONResponse(t, w, http.StatusOK, public.WorkerLeaseResult{ProcessDrainVersion: selection.ProcessDrainVersion, ProcessHost: selection.ProcessHost,
				RunContractVersion: 1, Run: wireRun("lease-refresh"), LeaseGeneration: "grant",
				LeaseToken:   "lease-refresh",
				TaskID:       "task-refresh",
				TaskSpec:     json.RawMessage(`{"name":"after refresh"}`),
				LeaseTimeout: time.Minute,
			})
		case "/daemon/" + daemonproto.MethodWorkerRefresh:
			refreshCalls.Add(1)
			refreshOnce.Do(func() { close(refreshStarted) })
			<-releaseRefresh
			refreshed.Store(true)
			writeJSONResponse(t, w, http.StatusOK, daemonproto.WorkerRefreshResult{Credential: rotatedCredential})
		default:
			t.Fatalf("unexpected plugin path %s", r.URL.Path)
		}
	}))
	t.Cleanup(server.Close)

	pm := plugin.NewPluginManager()
	if err := pm.Load([]plugin.DiscoveredPlugin{{
		Manifest: &plugin.Manifest{
			Name:      "remote-worker",
			Version:   "1.0.0",
			Transport: "http",
			Endpoint:  server.URL,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"daemon": &plugin.Component{Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainRecovery, Category: "execution", Trust: "cloud"}}},
			}),
		},
		Dir:    t.TempDir(),
		Source: plugin.SourceProject,
	}}); err != nil {
		t.Fatalf("Load plugin: %v", err)
	}
	if err := pm.Activate("remote-worker", []string{"daemon"}); err != nil {
		t.Fatalf("Activate plugin: %v", err)
	}
	t.Cleanup(func() { _ = pm.Close() })

	leaser, reporter, lifecycle := newPluginWorkerCredentialBackend(plugin.NewComponentRouter(pm), source, oldCredential)
	if reporter == nil || lifecycle == nil {
		t.Fatal("credential backend returned nil reporter/lifecycle")
	}

	const workers = 5
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			lease, err := leaser.LeaseTask(context.Background())
			if err != nil {
				errs <- err
				return
			}
			if lease == nil || lease.TaskID != "task-refresh" {
				errs <- executor.ErrNoTasks
				return
			}
		}()
	}

	select {
	case <-refreshStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for worker_refresh")
	}
	waitFor(t, 5*time.Second, func() bool {
		return leaseCalls.Load() >= workers
	})
	close(releaseRefresh)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("LeaseTask after refresh: %v", err)
		}
	}

	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("worker_refresh calls = %d, want 1", got)
	}
	saved, err := source.Load()
	if err != nil {
		t.Fatalf("load persisted credential: %v", err)
	}
	if saved.AccessToken != rotatedCredential.AccessToken || saved.RefreshToken != rotatedCredential.RefreshToken {
		t.Fatalf("persisted credential = %#v, want rotated %#v", saved, rotatedCredential)
	}

	// A fresh backend built with the same Source observes the rotated
	// credential because refresh persisted through the host-owned Source.
	leaser, _, _ = newPluginWorkerCredentialBackend(plugin.NewComponentRouter(pm), source, rotatedCredential)
	lease, err := leaser.LeaseTask(context.Background())
	if err != nil {
		t.Fatalf("fresh backend LeaseTask: %v", err)
	}
	if lease.TaskID != "task-refresh" {
		t.Fatalf("fresh backend task id = %q, want task-refresh", lease.TaskID)
	}
	if got := refreshCalls.Load(); got != 1 {
		t.Fatalf("worker_refresh calls after fresh backend = %d, want still 1", got)
	}
}

func TestPluginWorkerCredentialBackend_RefreshesOnNotRegistered(t *testing.T) {
	withProcessRecoveryFakeIdentity(t)
	oldCredential := workercred.Credential{
		AccessToken:       "old.worker.jwt",
		AccessTokenExpiry: time.Now().Add(time.Hour),
		RefreshToken:      "old-refresh",
		WorkerID:          "worker-not-registered-refresh",
		Attributes:        map[string]string{"tenant_id": "tenant-refresh"},
	}
	rotatedCredential := workercred.Credential{
		AccessToken:       "new.worker.jwt",
		AccessTokenExpiry: time.Now().Add(2 * time.Hour),
		RefreshToken:      "new-refresh",
		WorkerID:          "worker-not-registered-refresh",
		Attributes:        map[string]string{"tenant_id": "tenant-refresh"},
	}
	source := &memoryWorkerCredentialSource{credential: oldCredential}
	mock := &notRegisteredMockTransport{rotatedCredential: rotatedCredential}

	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("remote-worker", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: &plugin.Manifest{Name: "remote-worker", Components: plugin.NewComponentMap(map[string]*plugin.Component{"daemon": {Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainRecovery, Category: "execution", Trust: "cloud"}}}})},
			Source:   plugin.SourceProject,
		},
		Transport:   mock,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	t.Cleanup(func() { _ = pm.Close() })

	leaser, _, _ := newPluginWorkerCredentialBackend(plugin.NewComponentRouter(pm), source, oldCredential)
	lease, err := leaser.LeaseTask(context.Background())
	if err != nil {
		t.Fatalf("LeaseTask after NOT_REGISTERED refresh: %v", err)
	}
	if lease == nil || lease.TaskID != "task-after-not-registered" {
		t.Fatalf("lease = %#v, want task-after-not-registered", lease)
	}
	if got := mock.refreshCalls.Load(); got != 1 {
		t.Fatalf("worker_refresh calls = %d, want 1", got)
	}
	if got := mock.leaseCalls.Load(); got != 2 {
		t.Fatalf("worker_lease calls = %d, want 2", got)
	}
	saved, err := source.Load()
	if err != nil {
		t.Fatalf("load persisted credential: %v", err)
	}
	if saved.AccessToken != rotatedCredential.AccessToken || saved.RefreshToken != rotatedCredential.RefreshToken {
		t.Fatalf("persisted credential = %#v, want rotated %#v", saved, rotatedCredential)
	}
}

func TestPluginWorkerCredentialBackend_RefreshIdentityMismatchFailsClosed(t *testing.T) {
	withProcessRecoveryFakeIdentity(t)
	oldCredential := workercred.Credential{
		AccessToken:       "old.worker.jwt",
		AccessTokenExpiry: time.Now().Add(time.Hour),
		RefreshToken:      "old-refresh",
		WorkerID:          "worker-refresh-plugin",
		Attributes:        map[string]string{"tenant_id": "tenant-refresh"},
	}

	tests := []struct {
		name      string
		rotated   workercred.Credential
		wantError string
	}{
		{
			name: "worker id mismatch",
			rotated: workercred.Credential{
				AccessToken:       "new.worker.jwt",
				AccessTokenExpiry: time.Now().Add(2 * time.Hour),
				RefreshToken:      "new-refresh",
				WorkerID:          "worker-other",
				Attributes:        map[string]string{"tenant_id": "tenant-refresh"},
			},
			wantError: "worker_id",
		},
		{
			name: "tenant id mismatch",
			rotated: workercred.Credential{
				AccessToken:       "new.worker.jwt",
				AccessTokenExpiry: time.Now().Add(2 * time.Hour),
				RefreshToken:      "new-refresh",
				WorkerID:          "worker-refresh-plugin",
				Attributes:        map[string]string{"tenant_id": "tenant-other"},
			},
			wantError: "scope_id",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			source := &memoryWorkerCredentialSource{credential: oldCredential}
			var refreshCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/daemon/" + public.MethodWorkerLease:
					http.Error(w, "worker credential expired", http.StatusUnauthorized)
				case "/daemon/" + daemonproto.MethodWorkerRefresh:
					refreshCalls.Add(1)
					writeJSONResponse(t, w, http.StatusOK, daemonproto.WorkerRefreshResult{Credential: tt.rotated})
				default:
					t.Fatalf("unexpected plugin path %s", r.URL.Path)
				}
			}))
			t.Cleanup(server.Close)

			pm := plugin.NewPluginManager()
			if err := pm.Load([]plugin.DiscoveredPlugin{{
				Manifest: &plugin.Manifest{
					Name:      "remote-worker",
					Version:   "1.0.0",
					Transport: "http",
					Endpoint:  server.URL,
					Components: plugin.NewComponentMap(map[string]*plugin.Component{
						"daemon": &plugin.Component{Enabled: true, Capabilities: []plugin.CapabilityDecl{{Name: public.CapabilityProcessDrainRecovery, Category: "execution", Trust: "cloud"}}},
					}),
				},
				Dir:    t.TempDir(),
				Source: plugin.SourceUser,
			}}); err != nil {
				t.Fatalf("Load plugin: %v", err)
			}
			if err := pm.Activate("remote-worker", []string{"daemon"}); err != nil {
				t.Fatalf("Activate plugin: %v", err)
			}
			t.Cleanup(func() { _ = pm.Close() })

			leaser, _, _ := newPluginWorkerCredentialBackend(plugin.NewComponentRouter(pm), source, oldCredential)
			_, err := leaser.LeaseTask(context.Background())
			if err == nil {
				t.Fatal("expected refresh identity mismatch error")
			}
			if !strings.Contains(err.Error(), tt.wantError) {
				t.Fatalf("error = %q, want %s mismatch", err.Error(), tt.wantError)
			}
			if got := refreshCalls.Load(); got != 1 {
				t.Fatalf("worker_refresh calls = %d, want 1", got)
			}
			saved, err := source.Load()
			if err != nil {
				t.Fatalf("load source after failed refresh: %v", err)
			}
			if saved.AccessToken != oldCredential.AccessToken || saved.WorkerID != oldCredential.WorkerID || saved.GetScope() != oldCredential.GetScope() {
				t.Fatalf("credential was persisted on mismatch: got %#v want original %#v", saved, oldCredential)
			}
		})
	}
}
