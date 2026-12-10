//go:build darwin

package maintenancehandoff_test

import (
	"bytes"
	"errors"
	"go/ast"
	"strings"
	"testing"

	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func m0StandinRegistrar(_ *pluginserver.Registry, _ pluginserver.InactiveM0Selection) (func() error, error) {
	return func() error { return nil }, nil
}

func m0HelperComposition(sources map[string][]byte) error {
	fail := func() error { return errors.New("provider helper bypassed production composition") }
	base := "plugins/weft-local/"
	host := "wefthq.dev/weft/plugins/weft-local/pluginserver"
	sqlite := "wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	required := []struct {
		file, fn string
		calls    []string
	}{
		{base + "pluginserver/maintenancehandoff/maintenance_host_storage_boundary_test.go", "m0ServeBoundaryProvider", []string{host + ".NewRegistry", host + ".RegisterInactiveM0Handlers", host + ".NewServer", host + ".NewServer.Serve"}},
		{base + "pluginserver/bridge_maintenance_backend.go", "RegisterInactiveM0Handlers", []string{"newInactiveM0Backend", "registerMaintenanceHandlers"}},
		{base + "pluginserver/bridge_maintenance_backend.go", "*inactiveM0Backend.Target", []string{"b.openLocked"}},
		{base + "pluginserver/bridge_maintenance_backend.go", "*inactiveM0Backend.openLocked", []string{sqlite + ".OpenM0Provider"}},
		{base + "internal/storage/sqlite/maintenance_sources.go", "OpenM0Provider", []string{"openM0ProviderExisting", "openM0ProviderExisting.completeM0Config"}},
		{base + "pluginserver/server.go", "*Server.Serve", []string{"s.serveFrames"}},
		{base + "pluginserver/server.go", "*Server.serveFrames", []string{"s.admitRequest"}},
		{base + "pluginserver/server.go", "*Server.admitRequest", []string{"s.queueRequest"}},
		{base + "pluginserver/server_queue.go", "*Server.queueRequest", []string{"s.respond"}},
		{base + "pluginserver/server.go", "*Server.respond", []string{"s.dispatchRequest"}},
		{base + "pluginserver/server.go", "*Server.dispatchRequest", []string{"s.dispatcher.HandleRequest"}},
		{base + "pluginserver/bridge_maintenance.go", "registerMaintenanceHandlers", []string{"wefthq.dev/weft/core/plugin/daemonproto.MaintenanceMethods", "registry.Register", "factory.Preflight", "factory.Target", "factory.Call"}},
		{base + "pluginserver/bridge_maintenance_backend.go", "*inactiveM0Backend.Call", []string{"b.openLocked.BeginMaintenanceSession", "b.openLocked.CurrentSession.Execute"}},
	}
	for _, r := range required {
		tree, e := m0ParseSource(sources[r.file])
		if e != nil {
			return fail()
		}
		calls, e := m0Calls(tree, r.fn)
		if e != nil {
			return fail()
		}
		for _, call := range r.calls {
			if calls[call] < 1 {
				return fail()
			}
		}
	}
	tree, e := m0ParseSource(sources[base+"pluginserver/maintenancehandoff/maintenance_host_storage_boundary_test.go"])
	if e != nil {
		return fail()
	}
	calls, e := m0Calls(tree, "TestM0ProviderBoundaryHelper")
	if e != nil || calls["m0ServeBoundaryProvider"] != 1 {
		return fail()
	}
	// Forbidden legacy construction/imports are checked only on the helper's real
	// provider graph, not the host-only coordinator/test-binary import closure.
	helper := tree.functions["m0ServeBoundaryProvider"]
	if helper == nil {
		return fail()
	}
	writes := map[string]int{}
	ast.Inspect(helper.Body, func(n ast.Node) bool {
		if a, ok := n.(*ast.AssignStmt); ok {
			for _, l := range a.Lhs {
				if id, ok := l.(*ast.Ident); ok {
					writes[id.Name]++
				}
			}
		}
		return true
	})
	if writes["registry"] != 1 || writes["server"] != 1 || writes["closeOwner"] != 1 {
		return fail()
	}
	// Bind the selected dispatcher and standard streams to the same production
	// objects, rather than merely mentioning an unused registrar/constructor.
	text := m0Node(helper.Body)
	for _, binding := range []string{"pluginserver.RegisterInactiveM0Handlers(registry, selected)", "pluginserver.NewServer(\"inactive-m0\", \"test\", []string{}, registry)", "server.Serve(ctx, os.Stdin, os.Stdout)"} {
		if !strings.Contains(text, binding) {
			return fail()
		}
	}
	provider, e := m0ParseSource(sources[base+"pluginserver/bridge_maintenance_backend.go"])
	if e != nil {
		return fail()
	}
	for _, fn := range []string{"newInactiveM0Backend", "*inactiveM0Backend.Call", "*inactiveM0Backend.Preflight"} {
		if _, e = m0Calls(provider, fn); e != nil {
			return fail()
		}
	}
	return nil
}

func TestM0ProviderHelperComposition(t *testing.T) {
	if e := m0HelperComposition(m0BoundarySources(t)); e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	// This is a compile-valid stand-in with the same signature; never used by the
	// actual helper. The in-memory control proves identity, not mere call shape.
	closeOwner, e := m0StandinRegistrar(pluginserver.NewRegistry(), pluginserver.InactiveM0Selection{})
	if e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	if e = closeOwner(); e != nil {
		t.Fatal(handoffCensusDiagnostic(e))
	}
	sources := m0BoundarySources(t)
	file := "plugins/weft-local/pluginserver/maintenancehandoff/maintenance_host_storage_boundary_test.go"
	old := []byte("\n\tcloseOwner, err := pluginserver.RegisterInactiveM0Handlers(registry, selected)")
	if bytes.Count(sources[file], old) != 1 {
		t.Fatal("composition mutation site not unique")
	}
	sources[file] = bytes.Replace(sources[file], old, []byte("\n\tcloseOwner, err := m0StandinRegistrar(registry, selected)"), 1)
	if m0HelperComposition(sources) == nil {
		t.Fatal("provider helper bypassed production composition")
	}
	t.Run("rejects missing dispatcher link", func(t *testing.T) {
		sources := m0BoundarySources(t)
		const file = "plugins/weft-local/pluginserver/server.go"
		call := []byte("s.dispatcher.HandleRequest(ctx, req.RequestID, req.Component, req.Method, req.Params)")
		if bytes.Count(sources[file], call) != 1 {
			t.Fatal("dispatcher mutation site is not unique")
		}
		sources[file] = bytes.Replace(sources[file], call, []byte("json.RawMessage(nil), error(nil)"), 1)
		if err := m0HelperComposition(sources); err == nil {
			t.Fatal("composition guard accepted a server that bypasses the dispatcher")
		} else {
			t.Logf("composition guard rejected the missing dispatcher call: %v", err)
		}
	})
}
