//go:build darwin || linux

package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/redaction"

	"golang.org/x/sys/unix"
	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/worker/logsink"
)

func TestWorkerCaptureEventWriterKeepsBlockingDescriptor(t *testing.T) {
	dataR, dataW := io.Pipe()
	ackR, ackW := io.Pipe()
	client := logsink.NewCaptureClient(dataW, ackR)
	defer func() { _ = client.Disconnect() }()
	defer func() { _ = dataR.Close() }()
	defer func() { _ = ackW.Close() }()
	restore := logsink.InstallCapture(client)
	defer restore()
	go func() {
		r := wire.NewReader(dataR)
		w := wire.NewWriter(ackW)
		for {
			raw, err := r.ReadFrame()
			if err != nil {
				return
			}
			var frame logsink.CaptureFrame
			if json.Unmarshal(raw, &frame) != nil {
				return
			}
			if frame.Op == "OPEN" {
				_ = w.WriteFrame(logsink.CaptureAck{Sequence: frame.Sequence, Status: "OK"})
			}
		}
	}()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	defer func() { _ = w.Close() }()
	fd := int(w.Fd()) // make the borrowed worker descriptor blocking once
	if err := unix.SetNonblock(fd, false); err != nil {
		t.Fatal(err)
	}
	write, closeWriter := workerEventWriter(w)
	if write == nil {
		t.Fatal("owned event writer unavailable")
	}
	defer func() { _ = closeWriter() }()
	flags, err := unix.FcntlInt(uintptr(fd), unix.F_GETFL, 0)
	if err != nil || flags&unix.O_NONBLOCK != 0 {
		t.Fatal("event output changed shared capture descriptor to O_NONBLOCK")
	}
	if _, err := write([]byte("safe event\n")); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerCaptureEventSanitizesBeforeEscaping(t *testing.T) {
	secret := "event\ncredential"
	payload, _ := json.Marshal(map[string]any{"State": secret, "From": "ordinary", "Visit": 1})
	item := dispatchDisplayEvent{event: executor.RunEvent{Kind: "state_ack", RunID: "run-fixture", Payload: payload}, confirmed: true}
	original := append([]byte(nil), payload...)
	var policy redaction.PatternPolicy
	safe, err := sanitizeWorkerDisplayEvent(item, redaction.New(secret), &policy)
	if err != nil {
		t.Fatal(err)
	}
	text, err := dispatchEventText(safe)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains([]byte(text), []byte("event\\ncredential")) || bytes.Contains([]byte(text), []byte("credential")) {
		t.Fatalf("event escaping bypassed original-value sanitization: %s", text)
	}
	if !bytes.Equal(item.event.Payload, original) || item.event.RunID != "run-fixture" {
		t.Fatal("presentation changed physical event")
	}
}

func TestWorkerCaptureEventSanitizesScalarFragments(t *testing.T) {
	payload, _ := json.Marshal(map[string]any{"State": "ordinary", "From": "pending", "Visit": 1234})
	item := dispatchDisplayEvent{event: executor.RunEvent{Kind: "state_ack", RunID: "control", Payload: payload}, confirmed: true}
	var policy redaction.PatternPolicy
	text, err := renderWorkerDisplayEvent(item, redaction.New("12345678"), &policy)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains([]byte(text), []byte("1234")) {
		t.Fatalf("numeric fragment reintroduced by event rendering: %s", text)
	}
	if !bytes.Contains([]byte(text), []byte("ordinary")) || !bytes.Contains([]byte(text), []byte("[REDACTED]")) {
		t.Fatal("scalar masking lost independent event controls")
	}
}

func TestWorkerCaptureEventPreservesEnvelopeIdentity(t *testing.T) {
	const secret = "abc12345"
	const runID = "01234567-89ab-4cde-8fab-0123456789ab"
	payload, err := json.Marshal(map[string]any{"State": secret, "From": "ordinary", "Visit": 1234})
	if err != nil {
		t.Fatal(err)
	}
	item := dispatchDisplayEvent{event: executor.RunEvent{Kind: "state_ack", RunID: runID, Attempt: 12, Sequence: 345, Payload: payload}, confirmed: true}
	matcher := redaction.New(secret)
	var policy redaction.PatternPolicy
	safe, err := sanitizeWorkerDisplayEvent(item, matcher, &policy)
	if err != nil {
		t.Fatal(err)
	}
	if safe.event.RunID != runID {
		t.Errorf("capture changed RunID: got %q want %q", safe.event.RunID, runID)
	}
	if safe.event.Kind != item.event.Kind || safe.event.Attempt != item.event.Attempt || safe.event.Sequence != item.event.Sequence {
		t.Error("capture changed envelope kind or correlation scalars")
	}
	var renderPolicy redaction.PatternPolicy
	text, err := renderWorkerDisplayEvent(item, matcher, &renderPolicy)
	if err != nil {
		t.Fatal(err)
	}
	const prefix = `run="01234567-89ab-4cde-8fab-0123456789ab" attempt=12 seq=345 `
	if !bytes.HasPrefix([]byte(text), []byte(prefix)) {
		t.Errorf("capture changed correlation prefix: got %q want prefix %q", text, prefix)
	}
	if bytes.Contains(safe.event.Payload, []byte(secret)) || bytes.Contains([]byte(text), []byte(secret)) || !bytes.Contains([]byte(text), []byte(`state="[REDACTED]"`)) {
		t.Errorf("payload secret was not masked: payload=%s rendered=%q", safe.event.Payload, text)
	}
	if !bytes.Contains([]byte(text), []byte("visit=1234")) {
		t.Errorf("ordinary scalar was over-masked: %q", text)
	}
}
