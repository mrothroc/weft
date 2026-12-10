package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
)

// TestStoreTaskLocker_RoutesDaemonLockUnlock asserts the host's protocol-backed
// completion locker dispatches daemon_lock / daemon_unlock over the daemon
// component with the {task_id, locker_id} wire shape the plugin handler
// (plugins/weft-local/pluginserver bridge_daemon_lock.go) expects. The lock
// ceremony itself (claim-for-locker + LockedBy) is exercised plugin-side by
// TestDaemonLock_RoundTrip; this test pins the host-side wire contract so the
// two cannot drift.
func TestStoreTaskLocker_RoutesDaemonLockUnlock(t *testing.T) {
	t.Parallel()

	type capturedCall struct {
		path   string
		params daemonproto.LockParams
	}
	calls := make(chan capturedCall, 4)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/daemon/daemon_") {
			t.Errorf("unexpected plugin path %s", r.URL.Path)
		}
		// The HTTP transport sends the method params as the raw request body.
		var p daemonproto.LockParams
		if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
			t.Errorf("decode params: %v", err)
		}
		calls <- capturedCall{path: r.URL.Path, params: p}
		// daemon_lock / daemon_unlock return a null result on success.
		writeJSONResponse(t, w, http.StatusOK, nil)
	}))
	t.Cleanup(server.Close)

	pm := plugin.NewPluginManager()
	if err := pm.Load([]plugin.DiscoveredPlugin{{
		Manifest: &plugin.Manifest{
			Name:      "lock-plugin",
			Version:   "1.0.0",
			Transport: "http",
			Endpoint:  server.URL,
			Components: plugin.NewComponentMap(map[string]*plugin.Component{
				"daemon": &plugin.Component{Enabled: true},
			}),
		},
		Dir:    t.TempDir(),
		Source: plugin.SourceProject,
	}}); err != nil {
		t.Fatalf("Load plugin: %v", err)
	}
	if err := pm.Activate("lock-plugin", []string{"daemon"}); err != nil {
		t.Fatalf("Activate plugin: %v", err)
	}

	router := plugin.NewComponentRouter(pm)
	if !router.HasDaemonProvider() {
		t.Fatal("router must report an active daemon provider")
	}
	locker := &storeTaskLocker{router: router}

	if err := locker.LockTask(context.Background(), "task-1", "worker-1"); err != nil {
		t.Fatalf("LockTask: %v", err)
	}
	if err := locker.UnlockTask(context.Background(), "task-1", "worker-1"); err != nil {
		t.Fatalf("UnlockTask: %v", err)
	}

	gotLock := <-calls
	if gotLock.path != "/daemon/daemon_lock" {
		t.Fatalf("first call path = %q, want /daemon/daemon_lock", gotLock.path)
	}
	if gotLock.params.TaskID != "task-1" || gotLock.params.LockerID != "worker-1" {
		t.Fatalf("lock params = %+v, want task-1/worker-1", gotLock.params)
	}

	gotUnlock := <-calls
	if gotUnlock.path != "/daemon/daemon_unlock" {
		t.Fatalf("second call path = %q, want /daemon/daemon_unlock", gotUnlock.path)
	}
	if gotUnlock.params.TaskID != "task-1" || gotUnlock.params.LockerID != "worker-1" {
		t.Fatalf("unlock params = %+v, want task-1/worker-1", gotUnlock.params)
	}
}

// TestStoreTaskLocker_NilRouterErrors asserts the protocol-backed locker fails
// loudly rather than silently no-op'ing when no daemon provider is wired.
func TestStoreTaskLocker_NilRouterErrors(t *testing.T) {
	t.Parallel()

	locker := &storeTaskLocker{router: nil}
	if err := locker.LockTask(context.Background(), "task-1", "worker-1"); err == nil {
		t.Fatal("LockTask with nil router must error, got nil")
	}
}
