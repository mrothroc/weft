package pluginserver_test

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/plugins/weft-local/pluginserver"
)

func TestServerFastRequestWhileSlowHandlerRuns(t *testing.T) {
	const waitLimit = 3 * time.Second
	slowEntered := make(chan struct{})
	slowRelease := make(chan struct{})
	releaseSlow := sync.OnceFunc(func() { close(slowRelease) })
	registry := pluginserver.NewRegistry()
	registry.Register("gates", "evaluate", func(ctx context.Context, params json.RawMessage) (json.RawMessage, error) {
		var request struct {
			GateName string `json:"gate_name"`
		}
		if err := json.Unmarshal(params, &request); err != nil {
			return nil, err
		}
		close(slowEntered)
		select {
		case <-slowRelease:
			return json.Marshal(map[string]any{"gate_name": request.GateName, "passed": true, "violations": []any{}})
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	registry.Register("daemon", "worker_process_record", func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"recorded":true}`), nil
	})

	pluginIn, hostOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	hostIn, pluginOut, err := os.Pipe()
	if err != nil {
		_ = pluginIn.Close()
		_ = hostOut.Close()
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	server := pluginserver.NewServer("fixture", "test", []string{"gates", "daemon"}, registry)
	done := make(chan struct{})
	var serveErr error
	go func() {
		defer close(done)
		defer func() { _ = pluginOut.Close() }()
		serveErr = server.Serve(ctx, pluginIn, pluginOut)
	}()
	defer func() {
		releaseSlow()
		cancel()
		_ = hostOut.Close()
		_ = hostIn.Close()
		_ = pluginIn.Close()
		_ = pluginOut.Close()
		select {
		case <-done:
		case <-time.After(waitLimit):
			t.Error("server did not stop during cleanup")
		}
	}()

	writer, reader := transport.NewWriter(hostOut), transport.NewReader(hostIn)
	writeFrame := func(frame any) {
		t.Helper()
		if err := writer.WriteFrame(frame); err != nil {
			t.Fatalf("write frame: %v", err)
		}
	}
	readFrame := func(timeoutMessage string, target any) {
		t.Helper()
		result := make(chan error, 1)
		go func() {
			frame, err := reader.ReadFrame()
			if err == nil {
				err = json.Unmarshal(frame, target)
			}
			result <- err
		}()
		select {
		case err := <-result:
			if err != nil {
				t.Fatalf("read frame: %v", err)
			}
		case <-time.After(waitLimit):
			t.Fatal(timeoutMessage)
		}
	}
	checkResponse := func(id, body, timeoutMessage string) {
		t.Helper()
		var response transport.Response
		readFrame(timeoutMessage, &response)
		if response.Type != transport.TypeResponse || response.RequestID != id || response.Error != nil || string(response.Result) != body {
			t.Fatalf("response for %q: got %+v with result %s, want success with %s", id, response, response.Result, body)
		}
	}

	writeFrame(transport.InitMessage{Type: transport.TypeInit, ProtocolVersion: transport.ProtocolVersion})
	var init transport.InitResponse
	readFrame("init response did not arrive", &init)
	if init.Type != transport.TypeInitResponse {
		t.Fatalf("init response type = %q, want %q", init.Type, transport.TypeInitResponse)
	}

	writeFrame(transport.Request{Type: transport.TypeRequest, Component: "gates", Method: "evaluate", RequestID: "slow", Params: json.RawMessage(`{"gate_name":"verification","lease_root_context":{"execution_id":"x"}}`)})
	select {
	case <-slowEntered:
	case <-time.After(waitLimit):
		t.Fatal("slow handler did not enter")
	}
	writeFrame(transport.Request{Type: transport.TypeRequest, Component: "daemon", Method: "worker_process_record", RequestID: "fast", Params: json.RawMessage(`{"binding":{"execution_id":"y"}}`)})
	checkResponse("fast", `{"recorded":true}`, "fast response did not arrive while the slow handler was held")
	releaseSlow()
	checkResponse("slow", `{"gate_name":"verification","passed":true,"violations":[]}`, "slow response did not arrive after release")

	writeFrame(transport.ShutdownMessage{Type: transport.TypeShutdown})
	select {
	case <-done:
		if serveErr != nil {
			t.Fatalf("serve: %v", serveErr)
		}
	case <-time.After(waitLimit):
		t.Fatal("server did not stop after shutdown")
	}
}
