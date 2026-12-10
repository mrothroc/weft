package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
)

// fakeStorageTransport is an in-process plugin.Transport that answers storage
// component requests according to a per-method script. It records the requests
// it sees so tests can assert what the boot probe actually sent on the wire.
type fakeStorageTransport struct {
	// reply maps a storage method name to the response it should produce.
	reply    map[string]fakeStorageReply
	requests []*plugin.Request
}

type fakeStorageReply struct {
	result json.RawMessage
	err    *plugin.ProtocolError
}

func (f *fakeStorageTransport) Send(_ context.Context, req *plugin.Request) (*plugin.Response, error) {
	f.requests = append(f.requests, req)
	r, ok := f.reply[req.Method]
	if !ok {
		// Any unscripted method (e.g. an entity-named call) is reported as
		// NOT_FOUND, modelling a provider that does not register that handler.
		return &plugin.Response{
			Type:      plugin.TypeResponse,
			Error:     &plugin.ProtocolError{Code: plugin.ProtocolCodeNotFound, Message: "no handler for " + req.Method},
			RequestID: req.RequestID,
		}, nil
	}
	return &plugin.Response{
		Type:      plugin.TypeResponse,
		Result:    r.result,
		Error:     r.err,
		RequestID: req.RequestID,
	}, nil
}

func (f *fakeStorageTransport) Listen(_ context.Context) <-chan plugin.Message {
	ch := make(chan plugin.Message)
	close(ch)
	return ch
}

func (f *fakeStorageTransport) Close() error { return nil }

// newStorageRouter builds a ComponentRouter whose sole active storage provider
// uses the given transport and manifest transport kind ("stdio"/"http").
func newStorageRouter(transportKind string, ft *fakeStorageTransport, consumesLocalStore ...bool) *plugin.ComponentRouter {
	manifest := &plugin.Manifest{Name: "fake-storage", Transport: transportKind}
	if len(consumesLocalStore) > 0 {
		manifest.ConsumesLocalStore = consumesLocalStore[0]
	}
	pm := plugin.NewPluginManager()
	pm.InsertTestPlugin("fake-storage", &plugin.ManagedPlugin{
		Discovered: plugin.DiscoveredPlugin{
			Manifest: manifest,
			Source:   plugin.SourceUser,
		},
		Transport:   ft,
		State:       plugin.StateActive,
		ActiveComps: map[string]bool{"storage": true},
	})
	return plugin.NewComponentRouter(pm)
}

// TestProbeStorageReadiness_NonSDLCProviderWithoutProjects is the core
// acceptance case: a non-SDLC stdio storage provider that serves the neutral
// readiness method but registers NO "projects" (or any other domain) entity
// boots successfully. Under the previous entity-named probe this provider would
// have failed boot with NOT_FOUND.
func TestProbeStorageReadiness_NonSDLCProviderWithoutProjects(t *testing.T) {
	ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{
		plugin.StorageMethodPing: {result: json.RawMessage(`{"ready":true}`)},
		// Deliberately NO "list" handler: this provider has no projects entity.
	}}
	if err := probeStorageReadiness(newStorageRouter("stdio", ft)); err != nil {
		t.Fatalf("probeStorageReadiness for non-SDLC provider = %v; want nil", err)
	}

	// The probe must have issued exactly the neutral readiness method and must
	// not have named any entity on the wire.
	if len(ft.requests) != 1 {
		t.Fatalf("probe issued %d storage requests; want 1", len(ft.requests))
	}
	req := ft.requests[0]
	if req.Component != "storage" || req.Method != plugin.StorageMethodPing {
		t.Fatalf("probe sent component=%q method=%q; want storage/%s", req.Component, req.Method, plugin.StorageMethodPing)
	}
	var params map[string]any
	if len(req.Params) > 0 {
		if err := json.Unmarshal(req.Params, &params); err != nil {
			t.Fatalf("decode probe params: %v", err)
		}
	}
	if _, named := params["entity"]; named {
		t.Fatalf("probe named an entity on the wire: %s", string(req.Params))
	}
}

// TestProbeStorageReadiness_ProviderWithoutReadinessMethodStillBoots verifies
// graceful degradation: a provider that does not implement the readiness method
// (NOT_FOUND, the in-process "no handler" signal) must not fail boot.
func TestProbeStorageReadiness_ProviderWithoutReadinessMethodStillBoots(t *testing.T) {
	ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{}} // ping -> NOT_FOUND
	if err := probeStorageReadiness(newStorageRouter("stdio", ft)); err != nil {
		t.Fatalf("probeStorageReadiness for readiness-less provider = %v; want nil", err)
	}
}

// TestProbeStorageReadiness_UnsupportedMethodStillBoots verifies graceful
// degradation for a provider (e.g. the cloud storage backend over stdio) that
// gates methods against a fixed catalog and rejects the readiness method it does
// not implement with the non-canonical UNSUPPORTED_METHOD code. This is the
// regression for the cloud-storage-owns-the-component boot path.
func TestProbeStorageReadiness_UnsupportedMethodStillBoots(t *testing.T) {
	ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{
		plugin.StorageMethodPing: {err: &plugin.ProtocolError{
			Code:    plugin.StorageReadinessUnsupportedCode,
			Message: `storage does not support method "ping"`,
		}},
	}}
	if err := probeStorageReadiness(newStorageRouter("stdio", ft)); err != nil {
		t.Fatalf("probeStorageReadiness for catalog-gated provider = %v; want nil", err)
	}
}

// TestProbeStorageReadiness_BrokenStoreFailsClosed verifies that a real backing
// store failure (anything other than NOT_FOUND) fails boot closed with the
// canonical no-storage guard, preserving the provider's actionable detail.
func TestProbeStorageReadiness_BrokenStoreFailsClosed(t *testing.T) {
	ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{
		plugin.StorageMethodPing: {err: &plugin.ProtocolError{
			Code:    plugin.ProtocolCodeInternal,
			Message: "incompatible local database; move it aside or export+reimport",
		}},
	}}
	err := probeStorageReadiness(newStorageRouter("stdio", ft))
	if err == nil {
		t.Fatal("probeStorageReadiness against a broken store returned nil; want fail-closed error")
	}
	if !strings.Contains(err.Error(), "no storage backend available") {
		t.Fatalf("probe error = %v; want no-storage guard", err)
	}
	if !strings.Contains(err.Error(), "incompatible local database") {
		t.Fatalf("probe error = %v; want preserved provider detail", err)
	}
}

// TestProbeStorageReadiness_HTTPTransportSkipped verifies the probe is
// stdio-gated: an http (cloud) storage backend is never probed at boot, so a
// transient cloud blip cannot fail-close the runtime.
func TestProbeStorageReadiness_HTTPTransportSkipped(t *testing.T) {
	ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{
		plugin.StorageMethodPing: {err: &plugin.ProtocolError{Code: plugin.ProtocolCodeInternal, Message: "boom"}},
	}}
	if err := probeStorageReadiness(newStorageRouter("http", ft)); err != nil {
		t.Fatalf("probeStorageReadiness for http backend = %v; want nil (skipped)", err)
	}
	if len(ft.requests) != 0 {
		t.Fatalf("http backend was probed (%d requests); want 0", len(ft.requests))
	}
}

func TestPrepareStorageReadiness(t *testing.T) {
	for _, tc := range []struct {
		name      string
		transport string
		local     bool
		read      bool
		exists    bool
		wantStats int
		wantPings int
		wantError bool
	}{
		{name: "http-read-missing", transport: "http", read: true},
		{name: "stdio-undeclared-read-missing", transport: "stdio", read: true, wantPings: 1},
		{name: "stdio-read-missing", transport: "stdio", local: true, read: true, wantStats: 1, wantError: true},
		{name: "stdio-write-missing", transport: "stdio", local: true, wantStats: 1},
		{name: "stdio-write-existing", transport: "stdio", local: true, exists: true, wantStats: 1, wantPings: 1},
		{name: "stdio-read-existing", transport: "stdio", local: true, read: true, exists: true, wantStats: 1, wantPings: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := filepath.Join(t.TempDir(), "store.db")
			if tc.exists {
				if err := os.WriteFile(db, nil, 0600); err != nil {
					t.Fatal(err)
				}
			} else if _, err := os.Stat(db); !os.IsNotExist(err) {
				t.Fatalf("fixture must have no store: %v", err)
			}
			ft := &fakeStorageTransport{reply: map[string]fakeStorageReply{
				plugin.StorageMethodPing: {result: json.RawMessage(`{"ready":true}`)},
			}}
			stats := 0
			stat := func(path string) (os.FileInfo, error) {
				stats++
				return os.Stat(path)
			}
			router := newStorageRouter(tc.transport, ft) // Undeclared capability by default.
			if tc.local {
				router = newStorageRouter(tc.transport, ft, true)
			}
			err := prepareStorageReadiness(router, db, "", tc.read, false, false, false, stat)
			if stats != tc.wantStats {
				t.Errorf("file-check calls = %d; want %d", stats, tc.wantStats)
			}
			if len(ft.requests) != tc.wantPings {
				t.Errorf("storage requests = %d; want %d", len(ft.requests), tc.wantPings)
			} else if tc.wantPings == 1 && ft.requests[0].Method != plugin.StorageMethodPing {
				t.Errorf("storage request = %q; want %q", ft.requests[0].Method, plugin.StorageMethodPing)
			}
			if (err != nil) != tc.wantError {
				t.Fatalf("prepareStorageReadiness = %v; wantError=%t", err, tc.wantError)
			}
			if tc.wantError && !strings.Contains(err.Error(), db) {
				t.Errorf("error %q does not name resolved path %q", err, db)
			}
			if !tc.exists {
				if _, err := os.Stat(db); !os.IsNotExist(err) {
					t.Fatalf("fake readiness must not create store: %v", err)
				}
			}
			t.Logf("transport=%s read=%t exists=%t file-checks=%d storage-requests=%d error=%v", tc.transport, tc.read, tc.exists, stats, len(ft.requests), err)
		})
	}
}
