package logsink

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"
	"time"

	wire "wefthq.dev/weft/core/plugin/transport"
)

type captureShortWriter struct{ bytes.Buffer }

func (w *captureShortWriter) Write(p []byte) (int, error) { return w.Buffer.Write(p[:min(3, len(p))]) }
func TestCaptureFrameFullWrites(t *testing.T) {
	var dst captureShortWriter
	frame := CaptureFrame{Version: 2, Op: "DATA", ID: 1, Sequence: 2, Data: []byte("safe full payload")}
	if err := NewCaptureFrameWriter(&dst).WriteFrame(frame); err != nil {
		t.Fatal(err)
	}
	var got CaptureFrame
	if err := json.Unmarshal(bytes.TrimSpace(dst.Bytes()), &got); err != nil || !bytes.Equal(got.Data, frame.Data) {
		t.Fatalf("managed frame lost bytes to short writes: %v %q", err, dst.Bytes())
	}
}

func TestCaptureSecretRegistrationWaitsForACK(t *testing.T) {
	dr, dw := io.Pipe()
	ar, aw := io.Pipe()
	client := NewCaptureClient(dw, ar)
	defer func() { _ = client.Disconnect() }()
	defer func() { _ = dr.Close() }()
	defer func() { _ = aw.Close() }()
	received := make(chan CaptureFrame, 1)
	go func() {
		raw, err := wire.NewReader(dr).ReadFrame()
		if err != nil {
			return
		}
		var frame CaptureFrame
		if json.Unmarshal(raw, &frame) == nil {
			received <- frame
		}
	}()
	done := make(chan error, 1)
	go func() { done <- client.Register([]string{"registration-control-token"}) }()
	var frame CaptureFrame
	select {
	case frame = <-received:
	case <-time.After(time.Second):
		t.Fatal("registration frame did not arrive")
	}
	select {
	case err := <-done:
		t.Fatalf("secret usable before collector ACK: %v", err)
	case <-time.After(30 * time.Millisecond):
	}
	if err := NewCaptureFrameWriter(aw).WriteFrame(CaptureAck{Sequence: frame.Sequence, Status: "OK"}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("registration did not finish after ACK")
	}
}

// A registration waits for acceptance, but cannot own the data mutex while it
// waits: fatal shutdown and already-open producers must still make progress.
func TestCaptureRegistrationACKDoesNotBlockExistingWriter(t *testing.T) {
	dr, dw := io.Pipe()
	ar, aw := io.Pipe()
	client := NewCaptureClient(dw, ar)
	defer func() { _ = client.Disconnect() }()
	defer func() { _ = dr.Close() }()
	defer func() { _ = aw.Close() }()
	reader := wire.NewReader(dr)
	opened := make(chan *CaptureWriter, 1)
	go func() {
		w, e := client.OpenOwned("diagnostic")
		if e == nil {
			opened <- w
		}
	}()
	raw, e := reader.ReadFrame()
	if e != nil {
		t.Fatal(e)
	}
	var open CaptureFrame
	if e = json.Unmarshal(raw, &open); e != nil {
		t.Fatal(e)
	}
	if e = NewCaptureFrameWriter(aw).WriteFrame(CaptureAck{Sequence: open.Sequence, Status: "OK"}); e != nil {
		t.Fatal(e)
	}
	var w *CaptureWriter
	select {
	case w = <-opened:
	case <-time.After(time.Second):
		t.Fatal("OPEN ACK did not release writer")
	}
	registered := make(chan error, 1)
	go func() { registered <- client.Register([]string{"new-registration-token"}) }()
	raw, e = reader.ReadFrame()
	if e != nil {
		t.Fatal(e)
	}
	var registration CaptureFrame
	if e = json.Unmarshal(raw, &registration); e != nil {
		t.Fatal(e)
	}
	written := make(chan error, 1)
	go func() { _, e := w.Write([]byte("existing producer")); written <- e }()
	frameRead := make(chan []byte, 1)
	go func() { b, _ := reader.ReadFrame(); frameRead <- b }()
	select {
	case raw = <-frameRead:
	case <-time.After(time.Second):
		t.Fatal("ACK wait holds the managed data lock")
	}
	var data CaptureFrame
	if e = json.Unmarshal(raw, &data); e != nil || data.Op != "DATA" {
		t.Fatalf("data failed during registration: %s %v", raw, e)
	}
	if e = <-written; e != nil {
		t.Fatal(e)
	}
	if e = NewCaptureFrameWriter(aw).WriteFrame(CaptureAck{Sequence: registration.Sequence, Status: "OK"}); e != nil {
		t.Fatal(e)
	}
	if e = <-registered; e != nil {
		t.Fatal(e)
	}
}
