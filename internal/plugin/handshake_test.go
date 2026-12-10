package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	transportproto "wefthq.dev/weft/core/plugin/transport"
)

func TestHandshake_Success(t *testing.T) {
	binary := buildHandshakePlugin(t, false)

	transport := NewStdioTransport(binary)
	if err := startTransportForHandshake(transport); err != nil {
		t.Fatalf("start: %v", err)
	}

	resp, err := Handshake(transport, slog.Default())
	if err != nil {
		t.Fatalf("Handshake: %v", err)
	}

	if resp.Name != "test-plugin" {
		t.Errorf("name = %q, want %q", resp.Name, "test-plugin")
	}
	if resp.ProtocolVersion != "1.0" {
		t.Errorf("version = %q, want %q", resp.ProtocolVersion, "1.0")
	}
	if len(resp.Components) == 0 {
		t.Error("expected at least one component")
	}

	_ = GracefulShutdown(transport)
}

func TestHandshake_VersionMismatch(t *testing.T) {
	binary := buildHandshakePlugin(t, true) // sends version "1.1"

	transport := NewStdioTransport(binary)
	if err := startTransportForHandshake(transport); err != nil {
		t.Fatalf("start: %v", err)
	}

	resp, err := Handshake(transport, slog.Default())
	if err != nil {
		t.Fatalf("Handshake: %v", err)
	}
	// Should still succeed but log warning.
	if resp.ProtocolVersion != "1.1" {
		t.Errorf("version = %q, want %q", resp.ProtocolVersion, "1.1")
	}

	_ = GracefulShutdown(transport)
}

func TestGracefulShutdown_ProcessExits(t *testing.T) {
	binary := buildHandshakePlugin(t, false)

	transport := NewStdioTransport(binary)
	if err := startTransportForHandshake(transport); err != nil {
		t.Fatalf("start: %v", err)
	}

	// Perform handshake first.
	_, err := Handshake(transport, slog.Default())
	if err != nil {
		t.Fatalf("Handshake: %v", err)
	}

	if err := GracefulShutdown(transport); err != nil {
		t.Errorf("GracefulShutdown: %v", err)
	}
}

func TestTerminateGracePeriodBoundary(t *testing.T) {
	if terminateGracePeriod != transportproto.DefaultTerminateGracePeriod {
		t.Fatalf("terminateGracePeriod = %s, want %s", terminateGracePeriod, transportproto.DefaultTerminateGracePeriod)
	}
	if terminateGracePeriod != 500*time.Millisecond {
		t.Fatalf("terminateGracePeriod = %s, want %s", terminateGracePeriod, 500*time.Millisecond)
	}
}

// startTransportForHandshake starts the transport without the readLoop goroutine
// since handshake reads directly from the shared reader.
func startTransportForHandshake(t *StdioTransport) error {
	var err error
	t.stdin, err = t.cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := t.cmd.StdoutPipe()
	if err != nil {
		return err
	}
	t.stderr, err = t.cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := t.cmd.Start(); err != nil {
		return err
	}
	t.reader = transportproto.NewReader(stdout)
	return nil
}

func buildHandshakePlugin(t *testing.T, mismatchVersion bool) string {
	t.Helper()
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	bin := filepath.Join(dir, "handshake-plugin")

	version := "1.0"
	if mismatchVersion {
		version = "1.1"
	}

	program := `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg map[string]interface{}
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}

		msgType, _ := msg["type"].(string)
		switch msgType {
		case "init":
			resp := map[string]interface{}{
				"type":             "init_response",
				"name":             "test-plugin",
				"version":          "1.0.0",
				"components":       []string{"gates"},
				"protocol_version": "` + version + `",
			}
			data, _ := json.Marshal(resp)
			fmt.Println(string(data))
		case "shutdown":
			os.Exit(0)
		}
	}
}
`

	if err := os.WriteFile(src, []byte(program), 0644); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("go", "build", "-o", bin, src)
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("building handshake plugin: %v", err)
	}

	return bin
}

// These tests mutate process-wide lifetime state and must not run in parallel.
func resetHostPersistentForTest(t *testing.T) {
	t.Helper()
	previous := hostPersistent.Swap(false)
	t.Cleanup(func() { hostPersistent.Store(previous) })
}

func TestHandshake_HostPersistentDefault(t *testing.T) {
	resetHostPersistentForTest(t)
	msg := captureHandshakeInit(t)
	if _, present := msg.Capabilities["host.persistent"]; present {
		t.Fatal("default handshake advertises host.persistent")
	}
}

func TestHandshake_HostPersistentDeclared(t *testing.T) {
	resetHostPersistentForTest(t)
	DeclareHostPersistent()
	DeclareHostPersistent() // Repeated declarations are harmless.
	// Startup and RecoverableTransport.startAndHandshakeLocked both call
	// Handshake. Fresh transports at this shared seam prove recovery inherits
	// the declaration without relying on state from the original transport.
	for _, name := range []string{"startup", "recovery"} {
		t.Run(name, func(t *testing.T) {
			msg := captureHandshakeInit(t)
			if !msg.Capabilities["host.persistent"] {
				t.Fatal("declared handshake missing host.persistent=true")
			}
		})
	}
	if _, present := transportproto.DefaultHostCapabilities()["host.persistent"]; present {
		t.Fatal("declaration mutated default capabilities")
	}
}

func TestHandshake_HostPersistentReset(t *testing.T) {
	resetHostPersistentForTest(t)
	t.Run("declared", func(t *testing.T) {
		resetHostPersistentForTest(t)
		DeclareHostPersistent()
	})
	if _, present := captureHandshakeInit(t).Capabilities["host.persistent"]; present {
		t.Fatal("persistent declaration leaked past test cleanup")
	}
}

type handshakeInitWriter struct{ bytes.Buffer }

func (*handshakeInitWriter) Close() error { return nil }

func (*handshakeInitWriter) SetWriteDeadline(time.Time) error { return nil }

func captureHandshakeInit(t *testing.T) InitMessage {
	t.Helper()
	input := &handshakeInitWriter{}
	stdio := &StdioTransport{
		stdin:  input,
		reader: transportproto.NewReader(strings.NewReader(`{"type":"init_response","protocol_version":"1.0","name":"test-plugin"}` + "\n")),
	}
	if _, err := Handshake(stdio, nil); err != nil {
		t.Fatalf("Handshake: %v", err)
	}
	var msg InitMessage
	if err := json.Unmarshal(input.Bytes(), &msg); err != nil {
		t.Fatalf("decode init: %v", err)
	}
	return msg
}

func TestHandshake_SharedReaderRetainsBufferedFrame(t *testing.T) {
	init, err := json.Marshal(map[string]any{"type": "init_response", "protocol_version": "1.0", "name": "large", "padding": strings.Repeat("x", 2<<20)})
	if err != nil {
		t.Fatal(err)
	}
	transport := NewStdioTransport("unused")
	transport.stdin = discardHandshakeWriter{}
	transport.reader = transportproto.NewReader(bytes.NewReader(append(init, []byte("\n{\"type\":\"response\",\"request_id\":\"after-init\"}\n")...)))
	if _, err := Handshake(transport, nil); err != nil {
		t.Fatalf("large init failed: %v", err)
	}
	next, err := transport.reader.ReadFrame()
	if err != nil || !bytes.Contains(next, []byte("after-init")) {
		t.Fatalf("shared reader lost buffered next frame: %q, %v", next, err)
	}
}

type discardHandshakeWriter struct{}

func (discardHandshakeWriter) Write(p []byte) (int, error) { return len(p), nil }
func (discardHandshakeWriter) Close() error                { return nil }

func (discardHandshakeWriter) SetWriteDeadline(time.Time) error { return nil }

func TestHandshake_OversizedResponseTyped(t *testing.T) {
	transport := NewStdioTransport("unused")
	transport.stdin = discardHandshakeWriter{}
	transport.reader = transportproto.NewReader(strings.NewReader(`{"type":"init_response","padding":"`+strings.Repeat("x", 512)+`"}`+"\n"), transportproto.WithBuffer(128))
	_, err := Handshake(transport, nil)
	var protocol *ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != transportproto.ProtocolCodeFrameTooLarge {
		t.Fatalf("oversized init error = %v; want typed FRAME_TOO_LARGE", err)
	}
	if !strings.Contains(protocol.Message, "128-byte") || isPluginCrash(err) {
		t.Fatalf("incorrect startup size refusal: %v", err)
	}
}
