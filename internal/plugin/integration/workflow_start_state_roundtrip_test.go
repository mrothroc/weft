package integration_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/dispatch"
	internalmcp "wefthq.dev/weft/internal/mcp"
	internalplugin "wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime"
)

// These tests drive the host WorkflowStartStateResolver through the REAL
// StdioTransport to the REAL weft-local plugin process — no mock on either
// end, which is what release AQ AC3b requires.
//
// They live in internal/plugin/integration, NOT internal/pluginruntime,
// because they spawn a real plugin subprocess and the Makefile serializes
// subprocess-booting packages (TIMING_SENSITIVE_PKGS / _PKG_RE: the
// ./internal/plugin/... prefix) so CI cannot reintroduce plugin-boot flakes
// under a parallel runner's load. internal/pluginruntime does not match that
// regex (/internal/plugin($|/) requires "/" or end after "plugin", but the
// package is "pluginruntime"), so a subprocess test there would run in the
// 161-package parallel set and starve. internal/plugin/integration is inside
// the fence, already imports internal/pluginruntime (see
// v8_4_neutral_review_flow_test.go), and is imported by nothing, so it adds
// no import cycle.
//
// The binary is REUSED, not rebuilt: make's test targets depend on
// stage-bundled-binary, which builds $(BUNDLED_PLUGIN_BINARY) into the tree
// below. This matches the in-fence precedent at
// internal/app/explicit_store_paths_test.go, which also spawns the staged
// weft-local binary without a go build. A fresh `go build` here would (a)
// duplicate a binary `go test ./...` links against, and (b) make every test
// in the package pay it.

// stagedWeftLocalBinary resolves the staged plugin binary built by
// `make stage-bundled-binary` (the test target's prerequisite). No build is
// performed; a missing binary is reported as an instrument failure with the
// command that produces it.
func stagedWeftLocalBinary(t *testing.T) string {
	t.Helper()
	// Relative to this package's directory, so it resolves under `go test`
	// (the test binary's cwd is the package dir) and under `go test ./...`.
	binary, err := filepath.Abs("../bundled/staged/weft-local/bin/weft-local")
	if err != nil {
		t.Fatalf("resolve staged plugin binary path: %v", err)
	}
	if runtime.GOOS == "windows" {
		binary += ".exe"
	}
	if _, err := os.Stat(binary); err != nil {
		t.Fatalf("staged plugin binary %s not present (%v); run `make stage-bundled-binary` first", binary, err)
	}
	return binary
}

// TestWorkflowStartStateRoundTrip_RealStdio_RealPlugin drives the host
// WorkflowStartStateResolver through the real StdioTransport to the real
// weft-local binary. It proves the wire contract works end to end against a
// real task and a real resolved process: the plugin answers a MAPPED result
// for the design-stage path, sourced from the bundled software-engineering
// definition (status needs_design names its needs_design state).
func TestWorkflowStartStateRoundTrip_RealStdio_RealPlugin(t *testing.T) {
	transport := spawnStagedWeftLocal(t)

	pm := internalplugin.NewPluginManager()
	pm.InsertTestPlugin("weft-local", &internalplugin.ManagedPlugin{
		Discovered: internalplugin.DiscoveredPlugin{
			Manifest: &internalplugin.Manifest{Name: "weft-local"},
			Source:   internalplugin.SourceProject,
		},
		Transport: transport,
		State:     internalplugin.StateActive,
		// Both components are served by the same real plugin binary: the
		// daemon component for the ask itself and task/project reads, and the
		// tool components for the fixture creation the round trip needs.
		ActiveComps: map[string]bool{"daemon": true, "projects": true},
	})
	router := internalplugin.NewComponentRouter(pm)

	resolver := pluginruntime.NewProtocolWorkflowStartStateResolver(router)
	if resolver == nil {
		t.Fatal("resolver must be non-nil for a real router")
	}

	// Create a real project and a real task over the wire so the round trip has
	// a task whose workflow the plugin can actually resolve. Without a task the
	// plugin declines NOT_FOUND and the mapping would never be exercised.
	projectID := routeStringField(t, router, "projects", "create",
		map[string]any{"name": "roundtrip-2903"}, "id")
	taskID := routeStringField(t, router, "daemon", daemon.MethodTaskCreate,
		map[string]any{"container_id": projectID, "title": "round trip 2903"}, "task_id")

	// The design-stage path (AC3), over the real wire: needs_design is a
	// non-terminal, reachable state in the bundled software-engineering
	// definition, so the status names it and the answer is a clean entry.
	// The status is the literal wire value; the host must not import the
	// plugin's internal model package.
	status := "needs_design"
	answer, err := resolver.ResolveWorkflowStartState(t.Context(), internalmcp.WorkflowStartStateRequest{
		TaskID: taskID,
		Status: &status,
	})
	if err != nil {
		t.Fatalf("real plugin must map needs_design, got error: %v", err)
	}
	if answer.StartState != status {
		t.Errorf("StartState = %q, want %q", answer.StartState, status)
	}
	if answer.Source != daemonproto.WorkflowStartSourceStatusMatch {
		t.Errorf("Source = %q, want %q", answer.Source, daemonproto.WorkflowStartSourceStatusMatch)
	}
}

// TestWorkflowStartStateRoundTrip_RealStdio_TerminalStatusRefused is the
// ruling's headline behaviour over the REAL wire against the REAL bundled
// definition (operator ruling KB 181e1416-5998-45b1-93df-d4f1df9110e0).
//
// `completed` is BOTH a real SDLC status AND a terminal state in the bundled
// software-engineering definition (sdlc-contract/workflows/
// software-engineering.yaml: `completed` has `terminal: true`). The name
// matches a state, but naming a terminal state IS the definition of "no
// meaningful start state", so the plugin must DECLINE (reason=
// no_reachable_entry) and the host must classify it as WorkflowStartDeclined —
// NOT map-and-flag. The status is carried in the ask itself, so the task only
// needs to exist for the process to resolve; no task-status mutation is needed.
func TestWorkflowStartStateRoundTrip_RealStdio_TerminalStatusRefused(t *testing.T) {
	transport := spawnStagedWeftLocal(t)

	pm := internalplugin.NewPluginManager()
	pm.InsertTestPlugin("weft-local", &internalplugin.ManagedPlugin{
		Discovered: internalplugin.DiscoveredPlugin{
			Manifest: &internalplugin.Manifest{Name: "weft-local"},
			Source:   internalplugin.SourceProject,
		},
		Transport:   transport,
		State:       internalplugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true, "projects": true},
	})
	router := internalplugin.NewComponentRouter(pm)

	resolver := pluginruntime.NewProtocolWorkflowStartStateResolver(router)
	if resolver == nil {
		t.Fatal("resolver must be non-nil for a real router")
	}

	projectID := routeStringField(t, router, "projects", "create",
		map[string]any{"name": "roundtrip-terminal-2903"}, "id")
	taskID := routeStringField(t, router, "daemon", daemon.MethodTaskCreate,
		map[string]any{"container_id": projectID, "title": "terminal round trip 2903"}, "task_id")

	status := "completed"
	_, err := resolver.ResolveWorkflowStartState(t.Context(), internalmcp.WorkflowStartStateRequest{
		TaskID: taskID,
		Status: &status,
	})
	if err == nil {
		t.Fatal("a terminal status must be refused, got a mapped answer")
	}
	outcome, ok := dispatch.ClassifyWorkflowStartStateError(err)
	if !ok {
		t.Fatalf("error %v must be classifiable as a workflow_start_state outcome", err)
	}
	if outcome != internalmcp.WorkflowStartDeclined {
		t.Fatalf("outcome = %s, want %s (err = %v)", outcome, internalmcp.WorkflowStartDeclined, err)
	}
}

// routeStringField routes a real request through the real router and returns
// the named top-level string field of the JSON result. It is the small amount
// of wire plumbing the round-trip test needs so it can create its fixtures
// through the same transport the resolver uses.
func routeStringField(t *testing.T, router *internalplugin.ComponentRouter, component, method string, params map[string]any, key string) string {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal %s.%s params: %v", component, method, err)
	}
	resp, err := router.RouteComponent(t.Context(), component, &internalplugin.Request{
		Type:      internalplugin.TypeRequest,
		Component: component,
		Method:    method,
		Params:    raw,
		RequestID: component + "-" + method,
	})
	if err != nil {
		t.Fatalf("route %s.%s: %v", component, method, err)
	}
	if resp == nil || resp.Error != nil {
		t.Fatalf("route %s.%s returned protocol error: %+v", component, method, resp)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(resp.Result, &fields); err != nil {
		t.Fatalf("decode %s.%s result %s: %v", component, method, resp.Result, err)
	}
	value, ok := fields[key]
	if !ok {
		t.Fatalf("%s.%s result %s has no %q field", component, method, resp.Result, key)
	}
	var s string
	if err := json.Unmarshal(value, &s); err != nil {
		t.Fatalf("decode %s.%s field %q: %v", component, method, key, err)
	}
	return s
}

// TestWorkflowStartStateRoundTrip_RealStdio_MethodAbsent proves that when the
// real plugin does NOT have the method registered, the answer is a
// method-absence that the host can tell apart from a missing task — and that
// the host refuses rather than inferring (ADR 0015). The plugin here is the
// real binary reached through the real transport; we ask a method no bridge
// registers.
func TestWorkflowStartStateRoundTrip_RealStdio_MethodAbsent(t *testing.T) {
	transport := spawnStagedWeftLocal(t)

	pm := internalplugin.NewPluginManager()
	pm.InsertTestPlugin("weft-local", &internalplugin.ManagedPlugin{
		Discovered: internalplugin.DiscoveredPlugin{
			Manifest: &internalplugin.Manifest{Name: "weft-local"},
			Source:   internalplugin.SourceProject,
		},
		Transport:   transport,
		State:       internalplugin.StateActive,
		ActiveComps: map[string]bool{"daemon": true},
	})
	router := internalplugin.NewComponentRouter(pm)

	resp, err := router.RouteDaemon(t.Context(), &internalplugin.Request{
		Type:      internalplugin.TypeRequest,
		Component: "daemon",
		Method:    "workflow_start_state_absent_from_this_build",
		Params:    []byte(`{"task_id":"t","status":"todo"}`),
		RequestID: "roundtrip-method-absent",
	})
	// The stdio transport surfaces a plugin protocol error as a Go error rather
	// than a populated Response; accept either shape.
	var pe *internalplugin.ProtocolError
	switch {
	case err != nil:
		if !errors.As(err, &pe) {
			t.Fatalf("route error %T is not a protocol error: %v", err, err)
		}
	case resp != nil && resp.Error != nil:
		pe = resp.Error
	default:
		t.Fatal("expected a protocol error for an unregistered method")
	}
	if pe.Details[daemonproto.ErrorKindDetailKey] != daemonproto.ErrorKindMethodNotFound {
		t.Fatalf("error_kind = %v, want %q (a bare NOT_FOUND would also cover a missing task)",
			pe.Details[daemonproto.ErrorKindDetailKey], daemonproto.ErrorKindMethodNotFound)
	}
}

// spawnStagedWeftLocal starts the real staged weft-local binary over the real
// stdio transport, completes the real handshake, and starts the read loop. The
// returned transport is closed via t.Cleanup.
func spawnStagedWeftLocal(t *testing.T) *internalplugin.StdioTransport {
	t.Helper()
	homeDir := t.TempDir()
	dbDir := t.TempDir()

	transport := internalplugin.NewStdioTransport(stagedWeftLocalBinary(t))
	transport.SetEnv("HOME", homeDir)
	transport.SetEnv("WEFT_DB", filepath.Join(dbDir, "weft.db"))
	transport.SetEnv("WEFT_NO_KEYCHAIN", "1")
	transport.SetEnv("WEFT_BUNDLED_PLUGIN_CACHE", filepath.Join(homeDir, ".weft-cache"))
	transport.SetEnv("WEFT_API_URL", "")
	transport.SetEnv("WEFT_API_TOKEN", "")
	transport.SetEnv("WEFT_AUTH_TOKEN", "")

	if err := transport.Start(); err != nil {
		t.Fatalf("transport.Start: %v", err)
	}
	t.Cleanup(func() { _ = transport.Close() })

	if _, err := internalplugin.Handshake(transport, nil); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	transport.StartReadLoop()
	return transport
}
