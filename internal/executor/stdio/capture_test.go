package stdio

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/worker/logsink"
)

func TestStdioCaptureAcknowledgementBeforeLaunch(t *testing.T) {
	t.Setenv("WEFT_API_TOKEN", "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	dr, dw := io.Pipe()
	ar, aw := io.Pipe()
	client := logsink.NewCaptureClient(dw, ar)
	restore := logsink.InstallCapture(client)
	defer restore()
	defer func() { _ = client.Disconnect(); _ = dr.Close(); _ = aw.Close() }()
	ready, release, peerDone := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	defer unblock()
	var data strings.Builder
	var source string
	var shared bool
	var closed bool
	go func() {
		defer close(peerDone)
		reader := wire.NewReader(dr)
		writer := logsink.NewCaptureFrameWriter(aw)
		for {
			raw, err := reader.ReadFrame()
			if err != nil {
				return
			}
			var frame logsink.CaptureFrame
			if json.Unmarshal(raw, &frame) != nil {
				return
			}
			switch frame.Op {
			case "OPEN":
				source = frame.Source
				shared = frame.Shared == nil || *frame.Shared
				close(ready)
				<-release
			case "DATA":
				data.Write(frame.Data)
			case "CLOSE":
				closed = true
			}
			if frame.Op == "OPEN" || frame.Op == "ADD_SECRET" {
				if writer.WriteFrame(logsink.CaptureAck{Sequence: frame.Sequence, Status: "OK"}) != nil {
					return
				}
			}
		}
	}()
	marker := filepath.Join(t.TempDir(), "started")
	script := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, script, "#!/bin/sh\nprintf started > \"$1\"\nprintf 'IJKLMNOP STUVWXYZ\\n' >&2\nexit 0\n")
	done := make(chan error, 1)
	go func() {
		events, err := NewStdioExecutor(script, marker).Execute(t.Context(), t.TempDir(), &executor.Quest{Task: executor.TaskIdentity{ID: "task"}})
		if err == nil {
			for range events {
			}
		}
		done <- err
	}()
	select {
	case <-ready:
	case <-time.After(3 * time.Second):
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("child created output before capture OPEN acknowledgement")
		}
		t.Fatal("owned source never requested acknowledgement")
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("child launched before capture ACK: %v", err)
	}
	unblock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("engine did not finish after ACK")
	}
	_ = client.Disconnect()
	<-peerDone
	if source != "engine.stderr" || shared || !closed || strings.Contains(data.String(), "IJKLMNOP") || strings.Contains(data.String(), "STUVWXYZ") || !strings.Contains(data.String(), "[REDACTED]") {
		t.Fatalf("owned safe stderr stream: source=%s shared=%t closed=%t data=%q", source, shared, closed, data.String())
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("child never launched after ACK", err)
	}
}
