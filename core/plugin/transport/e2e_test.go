package transport

import (
	"encoding/json"
	"errors"
	"io"
	"sync"
	"testing"
	"time"
)

func TestEndToEnd_RequestResponseRoundTrip(t *testing.T) {
	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() { _ = hostIn.Close() })
	t.Cleanup(func() { _ = pluginOut.Close() })
	t.Cleanup(func() { _ = pluginIn.Close() })
	t.Cleanup(func() { _ = hostOut.Close() })

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		reader := NewReader(pluginIn)
		writer := NewWriter(pluginOut)
		line, err := reader.ReadFrame()
		if err != nil {
			t.Errorf("plugin ReadFrame() error = %v", err)
			return
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			t.Errorf("plugin json.Unmarshal() error = %v", err)
			return
		}
		resp := Response{
			Type:      TypeResponse,
			Result:    json.RawMessage(`{"accepted":true}`),
			RequestID: req.RequestID,
		}
		if err := writer.WriteFrame(resp); err != nil {
			t.Errorf("plugin WriteFrame() error = %v", err)
		}
	}()

	hostReader := NewReader(hostIn)
	hostWriter := NewWriter(hostOut)
	req := Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "check",
		Params:    json.RawMessage(`{"input":1}`),
		RequestID: "req-42",
	}
	if err := hostWriter.WriteFrame(req); err != nil {
		t.Fatalf("host WriteFrame() error = %v", err)
	}

	line, err := hostReader.ReadFrame()
	if err != nil {
		t.Fatalf("host ReadFrame() error = %v", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("host json.Unmarshal() error = %v", err)
	}
	if resp.RequestID != req.RequestID {
		t.Fatalf("RequestID = %q, want %q", resp.RequestID, req.RequestID)
	}
	var result struct {
		Accepted bool `json:"accepted"`
	}
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("result json.Unmarshal() error = %v", err)
	}
	if !result.Accepted {
		t.Fatal("Accepted = false, want true")
	}
	wg.Wait()
}

func TestEndToEnd_HandshakeNegotiation_Match(t *testing.T) {
	resp := endToEndHandshake(t, ProtocolVersion)
	got := Negotiate(ProtocolVersion, resp.ProtocolVersion)
	if !got.Compatible {
		t.Fatal("Compatible = false, want true")
	}
	if got.Warning != "" {
		t.Fatalf("Warning = %q, want empty", got.Warning)
	}
}

func TestEndToEnd_HandshakeNegotiation_Mismatch(t *testing.T) {
	resp := endToEndHandshake(t, "1.9")
	got := Negotiate(ProtocolVersion, resp.ProtocolVersion)
	if !got.Compatible {
		t.Fatal("Compatible = false, want true")
	}
	if got.Warning == "" {
		t.Fatal("Warning = empty, want non-empty")
	}
}

func TestEndToEnd_HandshakeNegotiation_MajorMismatch(t *testing.T) {
	resp := endToEndHandshake(t, "2.0")
	got := Negotiate(ProtocolVersion, resp.ProtocolVersion)
	if got.Compatible {
		t.Fatal("Compatible = true, want false for major mismatch")
	}
	if !errors.Is(got.Err, ErrIncompatibleMajorVersion) {
		t.Fatalf("Err = %v, want ErrIncompatibleMajorVersion", got.Err)
	}
}

func endToEndHandshake(t *testing.T, responseVersion string) InitResponse {
	t.Helper()

	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() { _ = hostIn.Close() })
	t.Cleanup(func() { _ = pluginOut.Close() })
	t.Cleanup(func() { _ = pluginIn.Close() })
	t.Cleanup(func() { _ = hostOut.Close() })

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		reader := NewReader(pluginIn)
		writer := NewWriter(pluginOut)
		line, err := reader.ReadFrame()
		if err != nil {
			t.Errorf("plugin ReadFrame() error = %v", err)
			return
		}
		var init InitMessage
		if err := json.Unmarshal(line, &init); err != nil {
			t.Errorf("plugin json.Unmarshal() error = %v", err)
			return
		}
		resp := InitResponse{
			Type:            TypeInitResponse,
			Name:            "sample",
			Version:         "v1.0.0",
			Components:      []string{"gates"},
			ProtocolVersion: responseVersion,
		}
		if err := writer.WriteFrame(resp); err != nil {
			t.Errorf("plugin WriteFrame() error = %v", err)
		}
	}()

	hostReader := NewReader(hostIn)
	hostWriter := NewWriter(hostOut)
	init := InitMessage{
		Type:            TypeInit,
		ProtocolVersion: ProtocolVersion,
		Capabilities:    DefaultHostCapabilities(),
	}
	if err := hostWriter.WriteFrame(init); err != nil {
		t.Fatalf("host WriteFrame() error = %v", err)
	}

	line, err := hostReader.ReadFrame()
	if err != nil {
		t.Fatalf("host ReadFrame() error = %v", err)
	}
	var resp InitResponse
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("host json.Unmarshal() error = %v", err)
	}
	wg.Wait()
	return resp
}

func TestEndToEnd_PingPong(t *testing.T) {
	hostIn, pluginOut := io.Pipe()
	pluginIn, hostOut := io.Pipe()
	t.Cleanup(func() { _ = hostIn.Close() })
	t.Cleanup(func() { _ = pluginOut.Close() })
	t.Cleanup(func() { _ = pluginIn.Close() })
	t.Cleanup(func() { _ = hostOut.Close() })

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		reader := NewReader(pluginIn)
		writer := NewWriter(pluginOut)
		line, err := reader.ReadFrame()
		if err != nil {
			t.Errorf("plugin ReadFrame() error = %v", err)
			return
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			t.Errorf("plugin json.Unmarshal() error = %v", err)
			return
		}
		if req.Method != MethodPing {
			t.Errorf("Method = %q, want %q", req.Method, MethodPing)
			return
		}
		payload, err := json.Marshal(NewPingResponse(time.Now()))
		if err != nil {
			t.Errorf("plugin json.Marshal() error = %v", err)
			return
		}
		resp := Response{Type: TypeResponse, Result: payload, RequestID: req.RequestID}
		if err := writer.WriteFrame(resp); err != nil {
			t.Errorf("plugin WriteFrame() error = %v", err)
		}
	}()

	hostReader := NewReader(hostIn)
	hostWriter := NewWriter(hostOut)
	req := Request{
		Type:      TypeRequest,
		Component: "plugin",
		Method:    MethodPing,
		Params:    json.RawMessage("{}"),
		RequestID: "ping-1",
	}
	if err := hostWriter.WriteFrame(req); err != nil {
		t.Fatalf("host WriteFrame() error = %v", err)
	}

	line, err := hostReader.ReadFrame()
	if err != nil {
		t.Fatalf("host ReadFrame() error = %v", err)
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		t.Fatalf("host json.Unmarshal() error = %v", err)
	}
	var ping PingResponse
	if err := json.Unmarshal(resp.Result, &ping); err != nil {
		t.Fatalf("ping json.Unmarshal() error = %v", err)
	}
	if _, err := time.Parse(time.RFC3339Nano, ping.Timestamp); err != nil {
		t.Fatalf("time.Parse() error = %v", err)
	}
	wg.Wait()
}
