// Package servertest holds the stdio harness the pluginserver test packages
// share, so each split test package drives the server through one copy.
package servertest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

// NewServer builds a plugin server whose project root is `root`.
// code.review confines file reads to the project root, so tests that exercise
// it must set the root to a directory containing the reviewed files.
func NewServer(t *testing.T, root string, options ...weftlocal.Option) *pluginserver.Server {
	t.Helper()
	dbPath := filepath.Join(root, "test.db")
	store, err := sqlite.New(dbPath, root, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	options = append(options, weftlocal.WithStore(store), weftlocal.WithProjectRoot(root))
	plugin, err := weftlocal.New("", options...)
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	registry := pluginserver.NewRegistry()
	components := pluginserver.RegisterPluginHandlers(registry, plugin)
	gateComponents := pluginserver.RegisterGateHandlers(registry, plugin)
	workflowComponents := pluginserver.RegisterWorkflowHandlers(registry, plugin)
	allComponents := append(components, append(gateComponents, workflowComponents...)...)
	sort.Strings(allComponents)
	return pluginserver.NewServer("weft-local", "0.1.0", allComponents, registry)
}

// StdioRoundtrip serves one framed request over in-memory pipes and returns
// its response, exercising init, request and shutdown framing.
func StdioRoundtrip(t *testing.T, server *pluginserver.Server, component, method string, params json.RawMessage) transport.Response {
	t.Helper()
	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Serve(context.Background(), pluginIn, pluginOut)
	}()

	hostWriter := transport.NewWriter(hostOut)
	hostReader := transport.NewReader(hostIn)

	if err := hostWriter.WriteFrame(transport.InitMessage{
		Type:            transport.TypeInit,
		ProtocolVersion: transport.ProtocolVersion,
		Capabilities:    transport.DefaultHostCapabilities(),
	}); err != nil {
		t.Fatalf("WriteFrame init: %v", err)
	}
	if _, err := hostReader.ReadFrame(); err != nil {
		t.Fatalf("ReadFrame init response: %v", err)
	}

	requestID := fmt.Sprintf("req-%s-%s-1", component, method)
	if err := hostWriter.WriteFrame(transport.Request{
		Type:      transport.TypeRequest,
		Component: component,
		Method:    method,
		Params:    params,
		RequestID: requestID,
	}); err != nil {
		t.Fatalf("WriteFrame %s.%s: %v", component, method, err)
	}

	frame, err := hostReader.ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame response: %v", err)
	}
	var resp transport.Response
	if err := json.Unmarshal(frame, &resp); err != nil {
		t.Fatalf("Unmarshal Response: %v", err)
	}
	if resp.RequestID != requestID {
		t.Fatalf("RequestID = %q, want %q", resp.RequestID, requestID)
	}

	if err := hostWriter.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown}); err != nil {
		t.Fatalf("WriteFrame shutdown: %v", err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("Serve error: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not shut down")
	}

	return resp
}

// TransitionResult is the workflows.transition result as the host decodes it.
type TransitionResult struct {
	Passed     bool             `json:"passed"`
	Violations []gate.Violation `json:"violations"`
}

// AssertNoProtocolError fails t when resp carries a protocol error.
func AssertNoProtocolError(t *testing.T, resp transport.Response) {
	t.Helper()
	if resp.Error != nil {
		t.Fatalf("unexpected protocol error: %v", resp.Error)
	}
}

// DecodeTransitionResult decodes a workflows.transition response.
func DecodeTransitionResult(t *testing.T, resp transport.Response) TransitionResult {
	t.Helper()
	var result TransitionResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("Unmarshal transition result: %v", err)
	}
	return result
}
