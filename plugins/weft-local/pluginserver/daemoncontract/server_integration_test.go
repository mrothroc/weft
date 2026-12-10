package daemoncontract_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/storage/sqlite"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func testServer(t *testing.T) *pluginserver.Server {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	store, err := sqlite.New(dbPath, tmpDir, false)
	if err != nil {
		t.Fatalf("sqlite.New: %v", err)
	}
	plugin, err := weftlocal.New("", weftlocal.WithStore(store))
	if err != nil {
		t.Fatalf("weftlocal.New: %v", err)
	}
	t.Cleanup(func() { _ = plugin.Close() })

	registry := pluginserver.NewRegistry()
	components := pluginserver.RegisterPluginHandlers(registry, plugin)
	return pluginserver.NewServer("weft-local", "0.1.0", components, registry)
}

type requestOnlyDispatcher struct{}

func (d *requestOnlyDispatcher) HandleRequest(ctx context.Context, requestID, component, method string, params json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}

func TestStdioServer_Handshake(t *testing.T) {
	t.Parallel()
	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	server := testServer(t)

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Serve(context.Background(), pluginIn, pluginOut)
	}()

	hostWriter := transport.NewWriter(hostOut)
	hostReader := transport.NewReader(hostIn)

	init := transport.InitMessage{
		Type:            transport.TypeInit,
		ProtocolVersion: transport.ProtocolVersion,
		Capabilities:    transport.DefaultHostCapabilities(),
	}
	if err := hostWriter.WriteFrame(init); err != nil {
		t.Fatalf("WriteFrame init: %v", err)
	}

	frame, err := hostReader.ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	var resp transport.InitResponse
	if err := json.Unmarshal(frame, &resp); err != nil {
		t.Fatalf("Unmarshal InitResponse: %v", err)
	}
	if resp.Type != transport.TypeInitResponse {
		t.Fatalf("Type = %q, want %q", resp.Type, transport.TypeInitResponse)
	}
	if resp.Name != "weft-local" {
		t.Fatalf("Name = %q, want %q", resp.Name, "weft-local")
	}
	if resp.ProtocolVersion != transport.ProtocolVersion {
		t.Fatalf("ProtocolVersion = %q, want %q", resp.ProtocolVersion, transport.ProtocolVersion)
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
}

func TestStdioServer_ContextCancellationStopsServe(t *testing.T) {
	t.Parallel()
	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	ctx, cancel := context.WithCancel(context.Background())
	server := testServer(t)

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Serve(ctx, pluginIn, pluginOut)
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

	cancel()

	select {
	case err := <-errCh:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("Serve error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not stop after context cancellation")
	}
}

func TestStdioServer_ShutdownCallsRegistryHook(t *testing.T) {
	t.Parallel()
	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	registry := pluginserver.NewRegistry()
	called := false
	hasDeadline := false
	registry.SetShutdownHook(func(ctx context.Context) error {
		called = true
		_, hasDeadline = ctx.Deadline()
		return nil
	})
	server := pluginserver.NewServer("weft-local", "0.1.0", nil, registry)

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
	if !called {
		t.Fatal("shutdown hook was not called")
	}
	if !hasDeadline {
		t.Fatal("shutdown hook context did not carry a deadline")
	}
}

func TestStdioServer_ShutdownWithRequestOnlyDispatcher(t *testing.T) {
	t.Parallel()
	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	server := pluginserver.NewServer("bare", "0.1.0", nil, &requestOnlyDispatcher{})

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
}

func TestStdioServer_Heartbeat(t *testing.T) {
	t.Parallel()
	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	server := testServer(t)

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

	if err := hostWriter.WriteFrame(transport.Request{
		Type:      transport.TypeRequest,
		Component: "plugin",
		Method:    transport.MethodPing,
		Params:    json.RawMessage("{}"),
		RequestID: "ping-test-1",
	}); err != nil {
		t.Fatalf("WriteFrame ping: %v", err)
	}

	frame, err := hostReader.ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	var resp transport.Response
	if err := json.Unmarshal(frame, &resp); err != nil {
		t.Fatalf("Unmarshal Response: %v", err)
	}
	if resp.RequestID != "ping-test-1" {
		t.Fatalf("RequestID = %q, want %q", resp.RequestID, "ping-test-1")
	}
	var ping transport.PingResponse
	if err := json.Unmarshal(resp.Result, &ping); err != nil {
		t.Fatalf("Unmarshal PingResponse: %v", err)
	}
	if _, err := time.Parse(time.RFC3339Nano, ping.Timestamp); err != nil {
		t.Fatalf("invalid timestamp %q: %v", ping.Timestamp, err)
	}

	if err := hostWriter.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown}); err != nil {
		t.Fatalf("WriteFrame shutdown: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("Serve error: %v", err)
	}
}

func TestStdioServer_ProjectListRoundtrip(t *testing.T) {
	t.Parallel()
	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() {
		_ = hostIn.Close()
		_ = pluginOut.Close()
		_ = pluginIn.Close()
		_ = hostOut.Close()
	})

	server := testServer(t)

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

	if err := hostWriter.WriteFrame(transport.Request{
		Type:      transport.TypeRequest,
		Component: "projects",
		Method:    "list",
		Params:    json.RawMessage(`{}`),
		RequestID: "req-projects-list-1",
	}); err != nil {
		t.Fatalf("WriteFrame projects.list: %v", err)
	}

	frame, err := hostReader.ReadFrame()
	if err != nil {
		t.Fatalf("ReadFrame: %v", err)
	}
	var resp transport.Response
	if err := json.Unmarshal(frame, &resp); err != nil {
		t.Fatalf("Unmarshal Response: %v", err)
	}
	if resp.RequestID != "req-projects-list-1" {
		t.Fatalf("RequestID = %q, want %q", resp.RequestID, "req-projects-list-1")
	}
	if resp.Error != nil {
		t.Fatalf("unexpected error: %v", resp.Error)
	}
	var result map[string]json.RawMessage
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("Unmarshal result: %v", err)
	}
	// Paginated list handlers (projects/tasks/releases/epics/designs/journeys/
	// decisions) return the {"items":[...],"pagination":{...}} envelope (aligned
	// local stdio list responses with the BFF/MCP paginated shape that
	// the storage adapter + CLI consumers already decode). Non-paginated
	// sub-resource lists still use {"data":[...]}.
	if _, ok := result["items"]; !ok {
		t.Fatalf("result missing 'items' key: %s", resp.Result)
	}
	if _, ok := result["pagination"]; !ok {
		t.Fatalf("result missing 'pagination' key: %s", resp.Result)
	}

	if err := hostWriter.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown}); err != nil {
		t.Fatalf("WriteFrame shutdown: %v", err)
	}
	if err := <-errCh; err != nil {
		t.Fatalf("Serve error: %v", err)
	}
}

type frameCountingDispatcher struct{ calls atomic.Int32 }

func (d *frameCountingDispatcher) HandleRequest(context.Context, string, string, string, json.RawMessage) (json.RawMessage, error) {
	d.calls.Add(1)
	return json.RawMessage(`{"ok":true}`), nil
}

func TestStdioServer_OversizedRequestRecovery(t *testing.T) {
	t.Parallel()
	for _, correlated := range []bool{true, false} {
		t.Run(map[bool]string{true: "correlated", false: "uncorrelated"}[correlated], func(t *testing.T) {
			hostIn, pluginOut := io.Pipe()
			pluginIn, hostOut := io.Pipe()
			// Frame transfer and recovery complete at the host's pace. End the
			// session explicitly; the test binary's timeout guards against deadlock.
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			t.Cleanup(func() { _ = hostIn.Close(); _ = pluginOut.Close(); _ = pluginIn.Close(); _ = hostOut.Close() })
			dispatcher := &frameCountingDispatcher{}
			server := pluginserver.NewServer("fixture", "test", nil, dispatcher)
			done := make(chan error, 1)
			go func() {
				err := server.Serve(ctx, pluginIn, pluginOut)
				_ = pluginIn.CloseWithError(err)
				_ = pluginOut.CloseWithError(err)
				done <- err
			}()
			writer, reader := transport.NewWriter(hostOut), transport.NewReader(hostIn)
			if err := writer.WriteFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: transport.ProtocolVersion}); err != nil {
				t.Fatal(err)
			}
			if _, err := reader.ReadFrame(); err != nil {
				t.Fatal(err)
			}
			id := ""
			if correlated {
				id = "oversized"
			}
			if err := writer.WriteFrame(transport.Request{Type: transport.TypeRequest, Component: "fixture", Method: "reject", Params: json.RawMessage(`"` + strings.Repeat("x", transport.DefaultMaxFrameBytes+1) + `"`), RequestID: id}); err != nil {
				t.Fatal(err)
			}
			line, err := reader.ReadFrame()
			if err != nil {
				t.Fatalf("oversized request ended session instead of returning FRAME_TOO_LARGE: %v", err)
			}
			var response transport.Response
			if err := json.Unmarshal(line, &response); err != nil {
				t.Fatal(err)
			}
			if response.RequestID != id || response.Error == nil || response.Error.Code != transport.ProtocolCodeFrameTooLarge {
				t.Fatalf("oversize refusal = %+v", response)
			}
			if !strings.Contains(response.Error.Message, strconv.Itoa(transport.DefaultMaxFrameBytes)) || response.Error.Details["limit_bytes"] != float64(transport.DefaultMaxFrameBytes) || response.Error.Details["direction"] != "request" {
				t.Fatalf("size refusal omitted the limit/direction: %+v", response.Error)
			}
			if dispatcher.calls.Load() != 0 {
				t.Fatal("oversized request reached dispatcher")
			}
			for _, req := range []transport.Request{
				{Type: transport.TypeRequest, Component: "fixture", Method: "valid", RequestID: "next"},
				{Type: transport.TypeRequest, Component: "plugin", Method: transport.MethodPing, RequestID: "ping"},
			} {
				if err := writer.WriteFrame(req); err != nil {
					t.Fatal(err)
				}
				line, err := reader.ReadFrame()
				if err != nil {
					t.Fatal(err)
				}
				response = transport.Response{}
				if err := json.Unmarshal(line, &response); err != nil {
					t.Fatal(err)
				}
				if response.RequestID != req.RequestID || response.Error != nil {
					t.Fatalf("next response = %+v", response)
				}
			}
			if dispatcher.calls.Load() != 1 {
				t.Fatalf("dispatcher calls = %d; want one valid request", dispatcher.calls.Load())
			}
			if err := writer.WriteFrame(transport.ShutdownMessage{Type: transport.TypeShutdown}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestStdioServer_OversizedInit(t *testing.T) {
	t.Parallel()
	input := `{"type":"init","padding":"` + strings.Repeat("x", transport.DefaultMaxFrameBytes+1) + `"}` + "\n"
	server := pluginserver.NewServer("fixture", "test", nil, &frameCountingDispatcher{})
	err := server.Serve(context.Background(), strings.NewReader(input), io.Discard)
	var size *transport.FrameSizeError
	if !errors.As(err, &size) || size.ErrorCode() != transport.ProtocolCodeFrameTooLarge {
		t.Fatalf("oversized init = %v; want typed size error", err)
	}
}
