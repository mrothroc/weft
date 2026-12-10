package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	wire "wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/redaction"
)

const cancellationChild = `package main
import (
 "encoding/json"
 "net/http"
 "os"
 "os/signal"
 "strconv"
 wire "wefthq.dev/weft/core/plugin/transport"
)
func main() {
 signals := make(chan os.Signal, 1)
 signal.Notify(signals, os.Interrupt)
 reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
 var held []string
 for {
  data, err := reader.ReadFrame(); if err != nil { return }
  var req wire.Request
  if json.Unmarshal(data, &req) != nil { return }
  if req.Type == wire.TypeShutdown { return }
  if req.Type == wire.TypeInit {
   if endpoint := os.Getenv("WEFT_TEST_CANCEL_INIT_ACK"); endpoint != "" {
    response, err := http.Get(endpoint + "?pid=" + strconv.Itoa(os.Getpid()))
    if err != nil { return }; response.Body.Close()
    <-signals; return
   }
   if writer.WriteFrame(wire.InitResponse{Type:wire.TypeInitResponse, Name:"cancel-fixture", ProtocolVersion:wire.ProtocolVersion}) != nil { return }
   continue
  }
  if req.Method == "hold" || req.Method == "block" {
   if writer.WriteFrame(wire.Progress{Type:wire.TypeProgress, RequestID:req.RequestID, Message:"received"}) != nil { return }
   if req.Method == "block" { <-signals; return }
   held = append(held, req.RequestID)
   continue
  }
  if writer.WriteFrame(wire.Response{Type:wire.TypeResponse, RequestID:req.RequestID, Result:json.RawMessage("{}")}) != nil { return }
  for _, id := range held {
   if writer.WriteFrame(wire.Response{Type:wire.TypeResponse, RequestID:id, Result:json.RawMessage("{}")}) != nil { return }
  }
  held = nil
 }
}`

const cancellationWatchdog = 3 * time.Second

func cancellationFixture(t *testing.T, binary string, wrapped bool) (*StdioTransport, *RecoverableTransport, pluginSender) {
	t.Helper()
	raw := NewStdioTransport(binary)
	if err := raw.Start(); err != nil {
		t.Fatal(err)
	}
	raw.StartReadLoop()
	rt := NewRecoverableTransport(binary, RecoveryConfig{RequestTimeout: time.Minute})
	rt.transport = raw
	var sender pluginSender = raw
	if wrapped {
		sender = rt
	}
	t.Cleanup(func() {
		// Unblock the intentionally broken implementation as well as the fix.
		if err := raw.stdin.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Error(err)
		}
		_ = raw.cmd.Process.Kill()
		_ = raw.Close()
		select {
		case <-raw.waitDone:
		case <-time.After(cancellationWatchdog):
			t.Error("child reaper did not finish")
		}
	})
	return raw, rt, sender
}

func cancelRequest(method string) *Request {
	return &Request{Type: TypeRequest, Component: "fixture", Method: method, Params: json.RawMessage(`{}`)}
}

func awaitCancellation(t *testing.T, result <-chan error, unblock func()) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(cancellationWatchdog):
		t.Error("Send did not unwind on cancellation before the blocker was released")
		unblock()
		select {
		case err := <-result:
			return err
		case <-time.After(cancellationWatchdog):
			t.Fatal("Send did not join after cleanup")
			return nil
		}
	}
}

type cancellationPingObserver struct {
	pluginSender
	counter ActiveRequestCounter
	pings   int
}

func (s *cancellationPingObserver) ActiveRequests() int32 { return s.counter.ActiveRequests() }
func (s *cancellationPingObserver) Send(ctx context.Context, req *Request) (*Response, error) {
	if req.Method == wire.MethodPing {
		s.pings++
	}
	return s.pluginSender.Send(ctx, req)
}

func assertCancellationHeartbeat(t *testing.T, raw *StdioTransport, rt *RecoverableTransport, sender pluginSender, healthy bool) {
	t.Helper()
	if raw.ActiveRequests() != 0 || rt.ActiveRequests() != 0 {
		t.Errorf("ActiveRequests after cancel: raw=%d wrapper=%d; want zero", raw.ActiveRequests(), rt.ActiveRequests())
	}
	raw.mu.Lock()
	if len(raw.pending) != 0 || len(raw.progressCallbacks) != 0 {
		t.Errorf("cancel leaked waiters/callbacks: %d/%d", len(raw.pending), len(raw.progressCallbacks))
	}
	raw.mu.Unlock()
	observer := &cancellationPingObserver{pluginSender: sender, counter: sender.(ActiveRequestCounter)}
	cfg := HeartbeatConfig{Timeout: cancellationWatchdog}
	var hook PluginUnhealthyHook
	_, wrapped := sender.(*RecoverableTransport)
	if !healthy && wrapped {
		cfg.MaxMisses = 1
		hook = NewIdleRestartPolicy(rt, "fixture", nil)
	}
	hd := NewHeartbeatDispatcher(observer, "fixture", hook, cfg)
	hd.doPing()
	if observer.pings != 1 || len(hd.LatencySamples()) != 1 {
		t.Errorf("next heartbeat skipped: sends=%d samples=%d", observer.pings, len(hd.LatencySamples()))
	}
	if healthy && hd.consecutiveMisses != 0 {
		t.Error("next heartbeat did not reach the healthy child")
	}
	if healthy {
		ctx, cancel := context.WithTimeout(context.Background(), cancellationWatchdog)
		defer cancel()
		if _, err := sender.Send(ctx, cancelRequest("echo")); err != nil {
			t.Errorf("request after late response failed: %v", err)
		}
	}
	if !healthy && wrapped {
		if observer.pings != 1 || !rt.failed || rt.CurrentTransport() != nil {
			t.Error("cancelled write did not reach heartbeat failure latch")
			return
		}
		rt.mu.Lock()
		rt.failedAt = time.Now().Add(-rt.config.FailedCooldown)
		rt.mu.Unlock()
		hd.doPing()
		fresh := rt.CurrentTransport()
		if observer.pings != 2 || fresh == nil || fresh == raw || hd.consecutiveMisses != 0 {
			t.Error("heartbeat did not recover cancelled write after cooldown")
		}
		t.Cleanup(func() { _ = rt.Close() })
	}
}

func TestCancellationAdmissionAndHeartbeat(t *testing.T) {
	binary := buildLifecyclePlugin(t, cancellationChild)
	for _, wrapped := range []bool{false, true} {
		t.Run(map[bool]string{false: "stdio", true: "recoverable"}[wrapped], func(t *testing.T) {
			raw, rt, sender := cancellationFixture(t, binary, wrapped)
			var unlock func()
			if wrapped {
				rt.mu.Lock()
				unlock = rt.mu.Unlock
			} else {
				raw.mu.Lock()
				unlock = raw.mu.Unlock
			}
			var once sync.Once
			release := func() { once.Do(unlock) }
			defer release()
			ctx, cancel := context.WithCancel(context.Background())
			result := make(chan error, 1)
			go func() { _, err := sender.Send(ctx, cancelRequest("echo")); result <- err }()
			cancel()
			err := awaitCancellation(t, result, release)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("admission cancellation = %v", err)
			}
			release()
			assertCancellationHeartbeat(t, raw, rt, sender, true)
		})
	}
}

func holdCancellationRequest(t *testing.T, sender pluginSender, method string) (context.CancelFunc, <-chan error) {
	t.Helper()
	ready := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	ctx = WithProgress(ctx, func(string) { ready <- struct{}{} })
	result := make(chan error, 1)
	go func() { _, err := sender.Send(ctx, cancelRequest(method)); result <- err }()
	select {
	case <-ready:
	case <-time.After(cancellationWatchdog):
		cancel()
		t.Fatal("child did not acknowledge complete frame")
	}
	return cancel, result
}

func TestCancellationResponseAndHeartbeat(t *testing.T) {
	binary := buildLifecyclePlugin(t, cancellationChild)
	for _, wrapped := range []bool{false, true} {
		t.Run(map[bool]string{false: "stdio", true: "recoverable"}[wrapped], func(t *testing.T) {
			raw, rt, sender := cancellationFixture(t, binary, wrapped)
			cancel, result := holdCancellationRequest(t, sender, "hold")
			cancel()
			if err := awaitCancellation(t, result, func() { _ = raw.stdin.Close() }); !errors.Is(err, context.Canceled) {
				t.Errorf("response cancellation = %v", err)
			}
			assertCancellationHeartbeat(t, raw, rt, sender, true)
		})
	}
}

// saturatingStdin reports a real full pipe, then attempts the remaining bytes.
// Its temporary deadline establishes saturation, never cancellation of Send.
type saturatingStdin struct {
	*os.File
	full      chan struct{}
	bytes     atomic.Int64
	active    atomic.Bool
	mu        sync.Mutex
	deadline  time.Time
	writeDone chan struct{}
}

func (w *saturatingStdin) SetWriteDeadline(deadline time.Time) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.deadline = deadline
	return w.File.SetWriteDeadline(deadline)
}

func (w *saturatingStdin) Write(data []byte) (int, error) {
	w.active.Store(true)
	defer w.active.Store(false)
	if w.writeDone != nil {
		defer close(w.writeDone)
	}
	if err := w.File.SetWriteDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		return 0, err
	}
	n, err := w.File.Write(data)
	w.bytes.Add(int64(n))
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		return n, err
	}
	w.mu.Lock()
	err = w.File.SetWriteDeadline(w.deadline)
	w.mu.Unlock()
	if err != nil {
		return n, err
	}
	close(w.full)
	m, err := w.File.Write(data[n:])
	w.bytes.Add(int64(m))
	return n + m, err
}

func TestCancellationFullPipeAndHeartbeat(t *testing.T) {
	binary := buildLifecyclePlugin(t, cancellationChild)
	for _, wrapped := range []bool{false, true} {
		t.Run(map[bool]string{false: "stdio", true: "recoverable"}[wrapped], func(t *testing.T) {
			raw, rt, sender := cancellationFixture(t, binary, wrapped)
			stop, held := holdCancellationRequest(t, sender, "block")
			stop()
			if err := awaitCancellation(t, held, func() { _ = raw.stdin.Close() }); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			writer := &saturatingStdin{File: raw.stdin.(*os.File), full: make(chan struct{})}
			raw.stdin = writer
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req := cancelRequest("echo")
			req.Params = json.RawMessage(`"` + string(makePayload(2<<20)) + `"`)
			result := make(chan error, 1)
			go func() { _, err := sender.Send(ctx, req); result <- err }()
			select {
			case <-writer.full:
			case <-time.After(cancellationWatchdog):
				_ = writer.Close()
				t.Fatal("pipe never saturated")
			}
			if !processAlive(raw.cmd.Process) {
				t.Fatal("full pipe child is not alive")
			}
			cancel()
			err := awaitCancellation(t, result, func() { _ = writer.Close() })
			if !errors.Is(err, context.Canceled) {
				t.Errorf("full pipe cancellation = %v", err)
			}
			if writer.active.Load() {
				t.Error("request writer still active after Send returned")
			}
			before := writer.bytes.Load()
			if before <= 0 || before >= int64(len(req.Params)) {
				t.Errorf("expected a torn prefix, wrote %d", before)
			}
			assertCancellationHeartbeat(t, raw, rt, sender, false)
			if err := raw.Close(); err != nil {
				t.Error(err)
			}
			if writer.bytes.Load() != before {
				t.Error("late write or shutdown suffix after cancelled Send")
			}
		})
	}
}

func makePayload(size int) []byte {
	data := make([]byte, size)
	for i := range data {
		data[i] = 'x'
	}
	return data
}

var _ io.WriteCloser = (*saturatingStdin)(nil)

// Unrelated callers' issued credentials must not turn a complete progress frame
// into a pending prefix. This used to prevent cancellation/heartbeat barriers
// and uncorrelatable-frame completion from ever being observed.
func TestStdioDiagnosticInventoryIsolation(t *testing.T) {
	if err := redaction.Issued.Admit("received-unrelated-authority", "ready-unrelated-authority"); err != nil {
		t.Fatal(err)
	}
	binary := buildLifecyclePlugin(t, cancellationChild)
	raw, _, sender := cancellationFixture(t, binary, false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	progress, result := make(chan string, 1), make(chan error, 1)
	go func() {
		_, err := sender.Send(WithProgress(ctx, func(s string) { progress <- s }), cancelRequest("hold"))
		result <- err
	}()
	select {
	case text := <-progress:
		if text != "received" {
			t.Fatalf("ordinary acknowledgment changed: %q", text)
		}
	case <-time.After(cancellationWatchdog):
		t.Fatal("complete progress frame held by unrelated inventory")
	}
	cancel()
	if err := awaitCancellation(t, result, func() { _ = raw.stdin.Close() }); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel identity lost: %v", err)
	}
}
