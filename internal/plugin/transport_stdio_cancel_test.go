package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
)

// cancelOnDeadlineStdin cancels the request context from inside the initial
// SetWriteDeadline call, so the cancellation lands after the deadline is set
// and before any byte is written. A later frame delivers its response directly
// to the transport's pending waiter, standing in for a stdout read loop.
type cancelOnDeadlineStdin struct {
	requestDeadline time.Time
	cancel          context.CancelFunc
	transport       *StdioTransport

	mu     sync.Mutex
	frames [][]byte
	bytes  int
}

func (w *cancelOnDeadlineStdin) SetWriteDeadline(deadline time.Time) error {
	if deadline.Equal(w.requestDeadline) {
		w.cancel()
	}
	return nil
}

func (w *cancelOnDeadlineStdin) Write(data []byte) (int, error) {
	w.mu.Lock()
	w.frames = append(w.frames, append([]byte(nil), data...))
	w.bytes += len(data)
	w.mu.Unlock()
	var frame struct {
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(data, &frame); err == nil && frame.RequestID != "" {
		w.transport.mu.Lock()
		ch := w.transport.pending[frame.RequestID]
		w.transport.mu.Unlock()
		if ch != nil {
			ch <- &Response{Type: TypeResponse, RequestID: frame.RequestID, Result: json.RawMessage(`{"kept":true}`)}
		}
	}
	return len(data), nil
}

func (*cancelOnDeadlineStdin) Close() error { return nil }

func (w *cancelOnDeadlineStdin) frameCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.frames)
}

func (w *cancelOnDeadlineStdin) byteCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.bytes
}

func TestStdioSendCancelledBeforeWriteKeepsTransport(t *testing.T) {
	raw := NewStdioTransport("unused")
	deadline := time.Now().Add(time.Hour)
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	stdin := &cancelOnDeadlineStdin{requestDeadline: deadline, cancel: cancel, transport: raw}
	raw.stdin = stdin

	if _, err := raw.Send(ctx, cancelRequest("echo")); !errors.Is(err, context.Canceled) {
		t.Fatalf("Send error = %v; want context.Canceled", err)
	}
	if got := stdin.byteCount(); got != 0 {
		t.Fatalf("cancelled-before-write byte count = %d; want 0", got)
	}
	raw.mu.Lock()
	terminal := raw.terminalErr
	raw.mu.Unlock()
	if terminal != nil {
		t.Fatalf("healthy transport retired: %v", terminal)
	}

	next, cancelNext := context.WithTimeout(context.Background(), time.Second)
	defer cancelNext()
	resp, err := raw.Send(next, cancelRequest("echo"))
	if err != nil {
		t.Fatalf("send after cancellation failed: %v", err)
	}
	if resp == nil || string(resp.Result) != `{"kept":true}` {
		t.Fatalf("response = %+v; want the fed-back result", resp)
	}
	if got := stdin.frameCount(); got != 1 {
		t.Fatalf("later frame count = %d; want 1", got)
	}
}

// tornFrameStdin writes a prefix of the frame and then fails with the request's
// own cancellation, simulating a frame that partially reached the pipe.
type tornFrameStdin struct {
	cancel context.CancelFunc
}

func (*tornFrameStdin) SetWriteDeadline(time.Time) error { return nil }
func (*tornFrameStdin) Close() error                     { return nil }

func (w *tornFrameStdin) Write(data []byte) (int, error) {
	n := len(data) / 2
	w.cancel()
	return n, context.Canceled
}

func TestStdioSendTornFrameRetiresTransport(t *testing.T) {
	raw := NewStdioTransport("unused")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	raw.stdin = &tornFrameStdin{cancel: cancel}

	if _, err := raw.Send(ctx, cancelRequest("echo")); err == nil {
		t.Fatal("torn frame write reported success")
	}
	raw.mu.Lock()
	terminal := raw.terminalErr
	raw.mu.Unlock()
	if terminal == nil || terminal.Code != ProtocolCodePluginCrashed || terminal.Message != "plugin stdin frame could not be completed" {
		t.Fatalf("torn frame terminal = %v; want plugin stdin frame could not be completed", terminal)
	}
	if _, err := raw.Send(context.Background(), cancelRequest("echo")); !isPluginCrash(err) {
		t.Fatalf("transport not retired after torn frame: %v", err)
	}
}
