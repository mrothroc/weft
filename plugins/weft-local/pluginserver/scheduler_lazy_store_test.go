package pluginserver

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	hostproto "wefthq.dev/weft/internal/daemon/daemonproto"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
)

func TestSchedulerDefaultLazyStoreContractAndLease(t *testing.T) {
	f := newRedispatchFixture(t)
	id := f.createTask(t, "lazy provider scheduler control")
	root := f.store.WorkflowProjectRoot()
	p, err := weftlocal.New(filepath.Join(root, "test.db"), weftlocal.WithProjectRoot(root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	r := NewRegistry()
	if _, err = RegisterDaemonSchedulerHandlers(r, p); err != nil {
		t.Fatal(err)
	}
	for _, request := range []struct {
		method string
		params any
	}{
		{daemonproto.MethodSchedulerLifecycleContract, daemonproto.DispatchLifecycleContractParams{Version: 1}},
		{daemonproto.MethodSchedulerLease, daemonproto.SchedulerLeaseParams{Version: 1}},
	} {
		params, err := json.Marshal(request.params)
		if err != nil {
			t.Fatal(err)
		}
		method := request.method
		raw, err := r.HandleRequest(t.Context(), "lazy-control", hostproto.ComponentDaemon, method, params)
		if err != nil {
			t.Fatalf("default lazy provider %s refused: %v", method, err)
		}
		if method == daemonproto.MethodSchedulerLease {
			lease, err := daemonproto.DecodeSchedulerWorkLease(raw)
			if err != nil || lease.Item.Key != id {
				t.Fatalf("valid lazy provider grant missing: %s %v", raw, err)
			}
		}
	}
}
