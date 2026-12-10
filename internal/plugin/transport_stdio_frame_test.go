package plugin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	coreplugin "wefthq.dev/weft/core/plugin"
	wire "wefthq.dev/weft/core/plugin/transport"
)

const frameSizePlugin = `package main
import (
 "encoding/json"
 "fmt"
 "os"
 "strings"
 wire "wefthq.dev/weft/core/plugin/transport"
)
func main() {
 reader, writer := wire.NewReader(os.Stdin), wire.NewWriter(os.Stdout)
 sequence, held := 0, ""
 reply := func(id string, size, paramsBytes int) error {
  result, _ := json.Marshal(map[string]any{"pid":os.Getpid(), "sequence":sequence,
   "payload":strings.Repeat("x", size), "params_bytes":paramsBytes})
  return writer.WriteFrame(wire.Response{Type:wire.TypeResponse, Result:result, RequestID:id})
 }
 for {
  line, err := reader.ReadFrame()
  if err != nil { return }
  var req wire.Request
  if json.Unmarshal(line, &req) != nil { return }
  switch req.Type {
  case wire.TypeInit:
   if writer.WriteFrame(wire.InitResponse{Type:wire.TypeInitResponse, Name:"frame-fixture",
    ProtocolVersion:wire.ProtocolVersion}) != nil { return }
  case wire.TypeShutdown:
   return
  case wire.TypeRequest:
   sequence++
   size := 0
   switch req.Method {
   case "large": size = 2<<20
   case "oversize": size = wire.DefaultMaxFrameBytes+1
   case "ambiguous", "duplicate", "metadata", "malformed", "orphan", "progress", "empty":
    barrier := string(req.Params) == "true"
    if barrier {
     if writer.WriteFrame(wire.Progress{Type:wire.TypeProgress, RequestID:req.RequestID, Message:"frame-ready"}) != nil { return }
    }
    payload := strings.Repeat("x", wire.DefaultMaxFrameBytes+1)
    suffix := ""
    switch req.Method {
    case "duplicate": suffix = ` + "`" + `,"request_id":"one","request_id":"two"` + "`" + `
    case "metadata": suffix = ` + "`" + `,"request_id":"` + "`" + ` + payload + ` + "`" + `"` + "`" + `
    case "malformed": suffix = ","
    case "orphan": suffix = ` + "`" + `,"request_id":"unknown"` + "`" + `
    case "progress": suffix = ` + "`" + `,"request_id":"held"` + "`" + `
    }
    typ := "response"
    if req.Method == "progress" { typ = "progress" }
    if _, err := fmt.Fprintf(os.Stdout, "{\"type\":%q,\"result\":%q%s}\n", typ, payload, suffix); err != nil { return }
    if barrier {
     if writer.WriteFrame(wire.Progress{Type:wire.TypeProgress, RequestID:"barrier", Message:"drained"}) != nil { return }
    }
    if req.Method == "orphan" || req.Method == "progress" {
     if reply(req.RequestID, 0, 0) != nil { return }
    }
    if req.Method == "empty" {
     if writer.WriteFrame(wire.Progress{Type:wire.TypeProgress, RequestID:"barrier", Message:"drained"}) != nil { return }
    }
    if held != "" { if reply(held, 0, 0) != nil { return }; held = "" }
    continue
   case "hold":
    held = req.RequestID
    if writer.WriteFrame(wire.Progress{Type:wire.TypeProgress, RequestID:held, Message:"ready"}) != nil { return }
    continue
   }
   if reply(req.RequestID, size, len(req.Params)) != nil { return }
   if held != "" {
    if reply(held, 0, 0) != nil { return }
    held = ""
   }
  }
 }
}
`

type frameFixtureReply struct {
	PID         int    `json:"pid"`
	Sequence    int    `json:"sequence"`
	Payload     string `json:"payload"`
	ParamsBytes int    `json:"params_bytes"`
}

type frameCountingStdin struct {
	io.WriteCloser
	bytes atomic.Int64
}

func (w *frameCountingStdin) Write(p []byte) (int, error) {
	n, err := w.WriteCloser.Write(p)
	w.bytes.Add(int64(n))
	return n, err
}

func (w *frameCountingStdin) SetWriteDeadline(deadline time.Time) error {
	return w.WriteCloser.(deadlineStdin).SetWriteDeadline(deadline)
}

func startFrameFixture(t *testing.T, binary string, recoverable bool) (pluginSender, *StdioTransport, *RecoverableTransport) {
	t.Helper()
	var raw *StdioTransport
	var rt *RecoverableTransport
	var sender pluginSender
	if recoverable {
		rt = NewRecoverableTransport(binary, RecoveryConfig{RequestTimeout: 10 * time.Second})
		if err := rt.StartForHandshake(); err != nil {
			t.Fatal(err)
		}
		raw, sender = rt.CurrentTransport(), rt
	} else {
		raw = NewStdioTransport(binary)
		if err := raw.Start(); err != nil {
			t.Fatal(err)
		}
		sender = raw
	}
	t.Cleanup(func() {
		if rt != nil {
			_ = rt.Close()
		} else {
			_ = raw.Close()
		}
	})
	if _, err := Handshake(raw, nil); err != nil {
		t.Fatal(err)
	}
	raw.StartReadLoop()
	return sender, raw, rt
}

func sendFrameFixture(t *testing.T, sender pluginSender, method string) frameFixtureReply {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := sender.Send(ctx, &Request{Type: TypeRequest, Component: "fixture", Method: method, Params: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatalf("%s request failed: %v", method, err)
	}
	var result frameFixtureReply
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func assertFrameSizeRefusal(t *testing.T, err error, direction string) {
	t.Helper()
	if isPluginCrash(err) || coreplugin.IsPluginCrash(err) {
		t.Error("frame-size refusal classified as plugin crash")
	}
	var pe *ProtocolError
	if !errors.As(err, &pe) || pe.Code != "FRAME_TOO_LARGE" {
		t.Errorf("oversize %s error = %v; want typed FRAME_TOO_LARGE", direction, err)
		return
	}
	if !strings.Contains(pe.Message, fmt.Sprint(wire.DefaultMaxFrameBytes)) {
		t.Errorf("size error hides %d-byte limit: %s", wire.DefaultMaxFrameBytes, pe.Message)
	}
	if fmt.Sprint(pe.Details["limit_bytes"]) != fmt.Sprint(wire.DefaultMaxFrameBytes) || pe.Details["direction"] != direction {
		t.Errorf("size details = %v; want limit_bytes and direction=%s", pe.Details, direction)
	}
}

func assertFrameFixtureRetained(t *testing.T, sender pluginSender, raw *StdioTransport, rt *RecoverableTransport, before frameFixtureReply) {
	t.Helper()
	raw.mu.Lock()
	exited := raw.exited
	remaining := len(raw.pending) + len(raw.progressCallbacks)
	raw.mu.Unlock()
	if exited || remaining != 0 {
		t.Errorf("size refusal retired transport or leaked waiters: exited=%t, remaining=%d", exited, remaining)
	}
	if rt != nil {
		rt.mu.Lock()
		failed, restarts, current := rt.failed, rt.restartCount, rt.transport
		rt.mu.Unlock()
		if failed || restarts != 0 || current != raw {
			t.Errorf("size refusal changed recovery state: failed=%t, restarts=%d, same transport=%t", failed, restarts, current == raw)
		}
	}
	after := sendFrameFixture(t, sender, "identity")
	if after.PID != before.PID || after.Sequence <= before.Sequence {
		t.Errorf("same plugin process was not reused: before=%+v, after=%+v", before, after)
	}
}

func TestStdioFrameSizes(t *testing.T) {
	binary := buildLifecyclePlugin(t, frameSizePlugin)
	for _, recoverable := range []bool{false, true} {
		t.Run(fmt.Sprintf("recoverable=%t", recoverable), func(t *testing.T) {
			t.Run("two_mib", func(t *testing.T) {
				sender, raw, rt := startFrameFixture(t, binary, recoverable)
				before := sendFrameFixture(t, sender, "identity")
				large := sendFrameFixture(t, sender, "large")
				if len(large.Payload) != 2<<20 || large.PID != before.PID {
					t.Fatal("2 MiB response changed or used another plugin")
				}
				assertFrameFixtureRetained(t, sender, raw, rt, before)
			})
			t.Run("large_request", func(t *testing.T) {
				sender, raw, rt := startFrameFixture(t, binary, recoverable)
				before := sendFrameFixture(t, sender, "identity")
				params := json.RawMessage(`"` + strings.Repeat("x", 2<<20) + `"`)
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				resp, err := sender.Send(ctx, &Request{Type: TypeRequest, Component: "fixture", Method: "echo", Params: params})
				if err != nil {
					t.Fatalf("valid 2 MiB request rejected: %v", err)
				}
				var result frameFixtureReply
				if err := json.Unmarshal(resp.Result, &result); err != nil {
					t.Fatal(err)
				}
				if result.ParamsBytes != len(params) || result.PID != before.PID {
					t.Fatalf("valid request changed: params_bytes=%d, pid=%d", result.ParamsBytes, result.PID)
				}
				assertFrameFixtureRetained(t, sender, raw, rt, before)
			})
			t.Run("oversized_response", func(t *testing.T) {
				sender, raw, rt := startFrameFixture(t, binary, recoverable)
				before := sendFrameFixture(t, sender, "identity")
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := sender.Send(ctx, &Request{Type: TypeRequest, Component: "fixture", Method: "oversize"})
				assertFrameSizeRefusal(t, err, "response")
				assertFrameFixtureRetained(t, sender, raw, rt, before)
			})
			t.Run("oversized_request", func(t *testing.T) {
				sender, raw, rt := startFrameFixture(t, binary, recoverable)
				before := sendFrameFixture(t, sender, "identity")
				counter := &frameCountingStdin{WriteCloser: raw.stdin}
				raw.stdin = counter
				// HTML escaping makes the encoded request exceed the cap even
				// though the raw JSON params are well below it.
				params := json.RawMessage(`"` + strings.Repeat("<", wire.DefaultMaxFrameBytes/6+1) + `"`)
				// A completed local size refusal must survive the recovery
				// wrapper's already-expired deadline without becoming TIMEOUT.
				if rt != nil {
					rt.mu.Lock()
					rt.config.RequestTimeout = -time.Nanosecond
					rt.mu.Unlock()
				}
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				_, err := sender.Send(WithProgress(ctx, func(string) {}), &Request{Type: TypeRequest, Component: "fixture", Method: "echo", Params: params})
				if rt != nil {
					rt.mu.Lock()
					rt.config.RequestTimeout = 10 * time.Second
					rt.mu.Unlock()
				}
				assertFrameSizeRefusal(t, err, "request")
				if counter.bytes.Load() != 0 {
					t.Errorf("oversized request wrote %d bytes to plugin stdin; want zero", counter.bytes.Load())
				}
				assertFrameFixtureRetained(t, sender, raw, rt, before)
			})
			t.Run("concurrent_isolation", func(t *testing.T) {
				sender, raw, rt := startFrameFixture(t, binary, recoverable)
				before := sendFrameFixture(t, sender, "identity")
				ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
				defer cancel()
				ready, held := make(chan struct{}, 1), make(chan error, 1)
				go func() {
					resp, err := sender.Send(WithProgress(ctx, func(string) { ready <- struct{}{} }), &Request{Type: TypeRequest, Component: "fixture", Method: "hold", RequestID: "held"})
					if err == nil {
						var result frameFixtureReply
						err = json.Unmarshal(resp.Result, &result)
						if err == nil && result.PID != before.PID {
							err = fmt.Errorf("held reply came from PID %d; want %d", result.PID, before.PID)
						}
					}
					held <- err
				}()
				select {
				case <-ready:
				case <-ctx.Done():
					t.Fatal("child did not acknowledge held request")
				}
				_, err := sender.Send(ctx, &Request{Type: TypeRequest, Component: "fixture", Method: "oversize", RequestID: "oversize"})
				assertFrameSizeRefusal(t, err, "response")
				if err := <-held; err != nil {
					t.Errorf("unrelated pending request failed: %v", err)
				}
				assertFrameFixtureRetained(t, sender, raw, rt, before)
			})
		})
	}
}

// These contexts deliberately have no deadline: only transport responses may
// resolve the calls. The test binary's -timeout is the final deadlock safety net.
func TestStdioUncorrelatableFrame(t *testing.T) {
	binary := buildLifecyclePlugin(t, frameSizePlugin)
	for _, method := range []string{"ambiguous", "duplicate", "metadata", "malformed", "orphan", "progress"} {
		for _, recoverable := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/recoverable=%t", method, recoverable), func(t *testing.T) {
				sender, raw, rt := startFrameFixture(t, binary, recoverable)
				// Reuse the HTTP tests' clock-seam pattern: wrapper requests
				// remain cancellable, but slow progress cannot expire a timer.
				if rt != nil {
					rt.timeoutContext = func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
						return context.WithCancel(parent)
					}
				}
				before := sendFrameFixture(t, sender, "identity")
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if _, ok := ctx.Deadline(); ok {
					t.Fatal("fixture context has a deadline")
				}
				ready, results := make(chan struct{}, 1), make(chan error, 2)
				go func() {
					_, err := sender.Send(WithProgress(ctx, func(string) { ready <- struct{}{} }), &Request{Type: TypeRequest, Method: "hold", RequestID: "held"})
					results <- err
				}()
				select {
				case <-ready:
				case err := <-results:
					t.Fatalf("held caller returned before hold barrier: %v", err)
				}

				// Reuse the fixture's progress barrier to stop the read loop
				// after the complete oversized frame, before any normal replies.
				// Interpose buffered mailboxes before that frame so delivery can
				// be checked without racing the caller goroutines' scheduling.
				type mailbox struct {
					caller chan *Response
					probe  chan *Response
				}
				mailboxes := make(map[string]mailbox)
				drained, release := make(chan struct{}), make(chan struct{})
				defer close(release)
				raw.mu.Lock()
				raw.progressCallbacks["barrier"] = func(string) {
					close(drained)
					<-release
				}
				raw.mu.Unlock()
				go func() {
					_, err := sender.Send(WithProgress(ctx, func(string) {
						raw.mu.Lock()
						defer raw.mu.Unlock()
						for id, ch := range raw.pending {
							probe := make(chan *Response, 1)
							mailboxes[id] = mailbox{caller: ch, probe: probe}
							raw.pending[id] = probe
						}
					}), &Request{Type: TypeRequest, Method: method, RequestID: "trigger", Params: json.RawMessage(`true`)})
					results <- err
				}()
				<-drained
				raw.mu.Lock()
				delete(raw.progressCallbacks, "barrier")
				raw.mu.Unlock()
				if len(mailboxes) != 2 {
					t.Fatalf("frame barrier captured %d pending callers; want 2", len(mailboxes))
				}
				if method == "orphan" || method == "progress" {
					// Identifiable control frames leave both callers pending;
					// forward their later normal replies after this assertion.
					raw.mu.Lock()
					for id, box := range mailboxes {
						if raw.pending[id] != box.probe || len(box.probe) != 0 {
							t.Errorf("identifiable control changed pending caller %s", id)
						}
						raw.pending[id] = box.caller
					}
					raw.mu.Unlock()
				} else {
					for id, box := range mailboxes {
						select {
						case resp := <-box.probe:
							box.caller <- resp
						default:
							t.Fatalf("completed ambiguous frame left deadline-free caller %s without a refusal", id)
						}
					}
				}
				// Unblock the read loop only after proving delivery. Callers
				// may take arbitrarily long to run, but already have responses.
				release <- struct{}{}
				for range 2 {
					err := <-results
					if method == "orphan" || method == "progress" {
						if err != nil {
							t.Errorf("identifiable control failed pending request: %v", err)
						}
						continue
					}
					assertFrameSizeRefusal(t, err, "response")
					var pe *ProtocolError
					if errors.As(err, &pe) && (pe.Details["correlation"] != "unavailable" || fmt.Sprint(pe.Details["affected_requests"]) != "2") {
						t.Errorf("fail-closed details = %v", pe.Details)
					}
				}
				assertFrameFixtureRetained(t, sender, raw, rt, before)
			})
		}
	}
}

func TestStdioAmbiguousFrameEmptySnapshot(t *testing.T) {
	binary := buildLifecyclePlugin(t, frameSizePlugin)
	sender, raw, rt := startFrameFixture(t, binary, false)
	before := sendFrameFixture(t, sender, "identity")
	drained := make(chan struct{}, 1)
	raw.mu.Lock()
	raw.progressCallbacks["barrier"] = func(string) { drained <- struct{}{} }
	raw.mu.Unlock()
	// A control frame with no pending entry lets the child emit an ambiguous
	// oversized line while the pending snapshot is empty.
	if _, err := io.WriteString(raw.stdin, `{"type":"request","method":"empty","request_id":"control"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-drained:
	case <-time.After(10 * time.Second):
		t.Fatal("empty snapshot drain barrier not reached")
	}
	raw.mu.Lock()
	delete(raw.progressCallbacks, "barrier")
	raw.mu.Unlock()
	assertFrameFixtureRetained(t, sender, raw, rt, before)
}

func TestStdioAmbiguousFrameCancellation(t *testing.T) {
	binary := buildLifecyclePlugin(t, frameSizePlugin)
	sender, raw, rt := startFrameFixture(t, binary, false)
	before := sendFrameFixture(t, sender, "identity")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready, held := make(chan struct{}, 1), make(chan error, 1)
	go func() {
		_, err := sender.Send(WithProgress(ctx, func(string) { ready <- struct{}{} }), &Request{Type: TypeRequest, Method: "hold", RequestID: "held"})
		held <- err
	}()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("hold barrier not reached")
	}
	result := make(chan error, 1)
	go func() {
		_, err := sender.Send(context.Background(), &Request{Type: TypeRequest, Method: "ambiguous", RequestID: "trigger"})
		result <- err
	}()
	cancel()
	select {
	case err := <-held:
		if !errors.Is(err, context.Canceled) {
			assertFrameSizeRefusal(t, err, "response")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("cancellation raced with drain and stranded caller")
	}
	select {
	case err := <-result:
		assertFrameSizeRefusal(t, err, "response")
	case <-time.After(10 * time.Second):
		t.Fatal("drain stranded uncanceled caller")
	}
	assertFrameFixtureRetained(t, sender, raw, rt, before)
}

func TestStdioSizeDiagnosticBounded(t *testing.T) {
	var output bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&output, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	raw := NewStdioTransport("unused")
	for _, correlated := range []bool{true, false} {
		raw.refuseOversizedResponse(&wire.FrameSizeError{Limit: 128, Observed: 32 << 20, Correlated: correlated, Type: TypeProgress, RequestID: strings.Repeat("secret-routing-marker", 1000)})
	}
	text := output.String()
	if strings.Count(text, "FRAME_TOO_LARGE") != 2 || !strings.Contains(text, `"limit_bytes":128`) {
		t.Fatalf("missing bounded frame diagnostics: %s", text)
	}
	if len(text) > 1024 || strings.Contains(text, "secret-routing-marker") {
		t.Fatal("size diagnostic exposed routing data or grew with its size")
	}
}
