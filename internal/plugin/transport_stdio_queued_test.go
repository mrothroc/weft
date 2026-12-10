package plugin

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

const queuedResponseChild = `package main
import (
 "encoding/json"
 "os"
 "syscall"
 wire "wefthq.dev/weft/core/plugin/transport"
)
func main() {
 reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
 data, err := reader.ReadFrame(); if err != nil { return }
 var req wire.Request
 if json.Unmarshal(data, &req) != nil { return }
 _ = writer.WriteFrame(wire.Progress{Type:wire.TypeProgress, RequestID:req.RequestID, Message:"received"})
 var release [1]byte
 if _,err := os.NewFile(3,"gate").Read(release[:]); err != nil { return }
 mode := os.Args[1]
 if mode == "crash" { os.Exit(7) }
 if mode == "signal" { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL); return }
 if mode == "zero" { return }
 if mode == "partial" { _,_ = os.Stdout.Write([]byte("{\"type\":\"response\",")); return }
 response := wire.Response{Type:wire.TypeResponse, RequestID:req.RequestID, Result:json.RawMessage("{\"committed\":true}")}
 if mode == "error" { response.Error = &wire.ProtocolError{Code:"DENIED",Message:"refused"} }
 if mode == "size-error" { response.Error = &wire.ProtocolError{Code:wire.ProtocolCodeFrameTooLarge,Message:"too large"} }
 if mode == "mismatch" { response.RequestID = "other-request" }
 if mode == "wrong-type" { response.Type = "unknown" }
 _ = writer.WriteFrame(response)
 _ = writer.WriteFrame(wire.Progress{Type:wire.TypeProgress,RequestID:req.RequestID,Message:"published"})
}`

func queuedTransport(t *testing.T, binary, mode string) (*RecoverableTransport, func()) {
	t.Helper()
	gate, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	raw := NewStdioTransport(binary, mode)
	raw.cmd.ExtraFiles = []*os.File{gate}
	rt := NewRecoverableTransport(binary, RecoveryConfig{RequestTimeout: time.Second}, mode)
	rt.transport = raw
	t.Cleanup(func() { _ = release.Close(); _ = raw.cmd.Process.Kill(); _ = raw.Close() })
	if err := raw.Start(); err != nil {
		t.Fatal(err)
	}
	_ = gate.Close()
	raw.StartReadLoop()
	return rt, func() {
		t.Helper()
		if _, err := release.Write([]byte{1}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQueuedDeadlineArbitration(t *testing.T) {
	binary := buildLifecyclePlugin(t, queuedResponseChild)
	for _, mode := range []string{"success", "error", "size-error", "crash", "signal", "zero", "partial", "mismatch", "wrong-type"} {
		t.Run(mode, func(t *testing.T) {
			rt, answer := queuedTransport(t, binary, mode)
			raw := rt.CurrentTransport()
			clock := &backstopClock{}
			rt.timeoutContext = clock.withTimeout
			entered, unblock, received := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var once sync.Once
			release := func() { once.Do(func() { close(unblock) }) }
			t.Cleanup(release)
			raw.onDeadlineWait = func() { close(entered); <-unblock }
			ctx := WithProgress(context.Background(), func(message string) {
				if message == "received" {
					close(received)
				}
			})
			req := &Request{Type: TypeRequest, Component: "test", Method: "commit", RequestID: "queued-request"}
			result := make(chan backstopResult, 1)
			go func() { resp, err := rt.Send(ctx, req); result <- backstopResult{resp, err} }()
			awaitBackstopSignal(t, received)
			raw.mu.Lock()
			mailbox := raw.pending[req.RequestID]
			raw.mu.Unlock()
			if mailbox == nil {
				t.Fatal("request has no registered waiter")
			}
			clock.advance(t, time.Second, time.Second)
			awaitBackstopSignal(t, entered)
			answer()
			awaitBackstopSignal(t, raw.waitDone)
			if len(mailbox) != 1 {
				t.Fatalf("queued responses = %d, want 1", len(mailbox))
			}
			if mode == "success" {
				raw.mu.Lock()
				waitErr := raw.waitErr
				raw.mu.Unlock()
				if waitErr != nil {
					t.Fatal(waitErr)
				}
			}
			release()
			got := awaitBackstopResult(t, result)
			if mode == "success" {
				if got.err != nil || got.response == nil || got.response.RequestID != req.RequestID || string(got.response.Result) != `{"committed":true}` {
					t.Fatalf("want correlated queued success, got (%v, %v)", got.response, got.err)
				}
				if rt.failed {
					t.Fatal("completed response spuriously latched failure")
				}
			} else {
				var pe *ProtocolError
				if !errors.As(got.err, &pe) || pe.Code != "PLUGIN_CRASHED" || !strings.Contains(pe.Message, "idle-only") {
					t.Fatalf("want PLUGIN_CRASHED with idle-only policy, got %v", got.err)
				}
				if !rt.failed || rt.CurrentTransport() != nil || !raw.closed {
					t.Fatal("active crash was not retired and latched")
				}
				if _, err := rt.Send(context.Background(), cancelRequest("next")); !isPluginCrash(err) {
					t.Fatalf("next request escaped latch: %v", err)
				}
			}
			if rt.restartCount != 0 || rt.ActiveRequests() != 0 || raw.ActiveRequests() != 0 {
				t.Fatal("unexpected restart or active request leak")
			}
			raw.mu.Lock()
			pending, callbacks := len(raw.pending), len(raw.progressCallbacks)
			raw.mu.Unlock()
			if pending != 0 || callbacks != 0 {
				t.Fatalf("waiter/callback leak: %d/%d", pending, callbacks)
			}
		})
	}
}

type queuedWriteReset struct {
	deadlineStdin
	written          bool
	blocked          bool
	entered, release chan struct{}
}

func (w *queuedWriteReset) Write(p []byte) (int, error) {
	n, err := w.deadlineStdin.Write(p)
	w.written = true
	return n, err
}
func (w *queuedWriteReset) SetWriteDeadline(d time.Time) error {
	err := w.deadlineStdin.SetWriteDeadline(d)
	if d.IsZero() && w.written && !w.blocked {
		w.blocked = true
		close(w.entered)
		<-w.release
	}
	return err
}

func TestQueuedBeforeExpiryBothReady(t *testing.T) {
	binary := buildLifecyclePlugin(t, queuedResponseChild)
	for _, expire := range []bool{false, true} {
		t.Run(map[bool]string{false: "response-fast-path", true: "both-ready"}[expire], func(t *testing.T) {
			rt, answer := queuedTransport(t, binary, "success")
			raw := rt.CurrentTransport()
			clock := &backstopClock{}
			rt.timeoutContext = clock.withTimeout
			reset := &queuedWriteReset{deadlineStdin: raw.stdin.(deadlineStdin), entered: make(chan struct{}), release: make(chan struct{})}
			raw.stdin = reset
			var once sync.Once
			release := func() { once.Do(func() { close(reset.release) }) }
			t.Cleanup(release)
			if !expire {
				raw.onDeadlineWait = func() { t.Error("response fast path consulted deadline hook") }
			}
			result := make(chan backstopResult, 1)
			go func() {
				resp, err := rt.Send(context.Background(), &Request{Type: TypeRequest, Component: "test", Method: "commit", RequestID: "before-expiry"})
				result <- backstopResult{resp, err}
			}()
			awaitBackstopSignal(t, reset.entered)
			answer()
			awaitBackstopSignal(t, raw.waitDone)
			if expire {
				clock.advance(t, time.Second, time.Second)
			}
			release()
			got := awaitBackstopResult(t, result)
			if got.err != nil || got.response == nil {
				t.Fatalf("queued-before-expiry success lost: %v", got.err)
			}
		})
	}
}
