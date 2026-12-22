package pluginserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/core/timefmt"
)

func orderedWorkerRequest(id, execution string) transport.Request {
	return framedRequest("daemon", "worker_renew", id, map[string]any{
		"execution_id": execution,
		"lease":        map[string]string{"token": execution, "generation": "1"},
	})
}

func TestServerSameKeyFIFO(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := NewRegistry()
		entered := make(chan int, 4)
		hold, release := framedBarrier(t)
		registry.Register("daemon", "worker_renew", func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			var p struct{ Index int }
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			entered <- p.Index
			if p.Index == 0 {
				select {
				case <-hold:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			return json.RawMessage("true"), nil
		})
		s := startFramedTestSession(t, registry, nil)
		send := func(i int, execution string) {
			r := orderedWorkerRequest(fmt.Sprint(i), execution)
			var p map[string]any
			if err := json.Unmarshal(r.Params, &p); err != nil {
				t.Fatal(err)
			}
			p["index"] = i
			s.send(framedRequest(r.Component, r.Method, r.RequestID, p))
		}
		send(0, "x")
		if got := requireFramedEvent(t, entered, "first handler"); got != 0 {
			t.Fatalf("first handler = %d", got)
		}
		send(1, "x")
		send(2, "x")
		send(3, "y")
		if got := requireFramedEvent(t, entered, "independent handler"); got != 3 {
			t.Fatalf("same-key handler %d overtook the held request", got)
		}
		if got := s.response().RequestID; got != "3" {
			t.Fatalf("independent response = %s", got)
		}
		release()
		for i := range 3 {
			if got := s.response().RequestID; got != fmt.Sprint(i) {
				t.Fatalf("same-key response = %s, want %d", got, i)
			}
		}
	})
}

func TestServerDuplicateOrderingKeysDoNotStall(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := NewRegistry()
		handler := func(context.Context, json.RawMessage) (json.RawMessage, error) {
			return json.RawMessage("true"), nil
		}
		registry.Register("tasks", "add_dep", handler)
		registry.Register("tasks", "get", handler)
		session := startFramedTestSession(t, registry, nil)

		request := framedRequest("tasks", "add_dep", "self-dependency", map[string]string{
			"task_id": "task", "depends_on_task_id": "task",
		})
		request.Deadline = timefmt.Format(time.Now().Add(time.Second))
		session.send(request)
		session.send(framedRequest("tasks", "get", "next", map[string]string{"task_id": "task"}))
		for _, id := range []string{"self-dependency", "next"} {
			reply := session.response()
			if reply.RequestID != id || reply.Error != nil || string(reply.Result) != "true" {
				t.Fatalf("response for %s = %+v, want handler success", id, reply)
			}
		}
	})
}

func TestServerGlobalBarrier(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewRegistry()
		first, releaseFirst := framedBarrier(t)
		barrier, releaseBarrier := framedBarrier(t)
		entered := make(chan string, 3)
		register := func(component, method string, hold <-chan struct{}) {
			r.Register(component, method, func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
				entered <- method
				select {
				case <-hold:
					return json.RawMessage("true"), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
		}
		register("gates", "evaluate", first)
		register("fixture", "barrier", barrier)
		register("daemon", "worker_renew", first)
		s := startFramedTestSession(t, r, nil)
		s.send(framedRequest("gates", "evaluate", "first", nil))
		requireFramedEvent(t, entered, "gate entering")
		s.send(framedRequest("fixture", "barrier", "barrier", nil))
		s.send(orderedWorkerRequest("last", "x"))
		synctest.Wait()
		select {
		case method := <-entered:
			t.Fatalf("%s overtook the held gate or its following GLOBAL barrier", method)
		default:
		}
		releaseFirst()
		if got := requireFramedEvent(t, entered, "barrier entering"); got != "barrier" {
			t.Fatalf("%s overtook the barrier", got)
		}
		synctest.Wait()
		select {
		case method := <-entered:
			t.Fatalf("%s started during the GLOBAL barrier", method)
		default:
		}
		releaseBarrier()
		for _, id := range []string{"first", "barrier", "last"} {
			if response := s.response(); response.RequestID != id || response.Error != nil {
				t.Fatalf("response = %+v, want success for %s", response, id)
			}
		}
	})
}

func TestServerQueuedExpiry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewRegistry()
		hold, release := framedBarrier(t)
		entered := make(chan struct{}, 3)
		r.Register("daemon", "worker_renew", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
			entered <- struct{}{}
			select {
			case <-hold:
				return json.RawMessage("true"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		s := startFramedTestSession(t, r, nil)
		s.send(orderedWorkerRequest("first", "x"))
		requireFramedEvent(t, entered, "first execution entering")
		request := orderedWorkerRequest("expired", "x")
		request.Deadline = timefmt.Format(time.Now().Add(time.Second))
		s.send(request)
		response := s.response()
		if response.RequestID != "expired" || response.Error == nil || response.Error.Code != transport.ProtocolCodeTimeout {
			t.Fatalf("queued deadline: %+v", response)
		}
		select {
		case <-entered:
			t.Fatal("queued request ran a handler before its wire deadline expired")
		default:
		}
		s.send(orderedWorkerRequest("next", "x"))
		release()
		for _, id := range []string{"first", "next"} {
			if response := s.response(); response.RequestID != id || response.Error != nil {
				t.Fatalf("response = %+v, want %s", response, id)
			}
		}
	})
}

func TestServerHeartbeatPrecedesDeregister(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := NewRegistry()
		entered := make(chan struct{})
		deregistered := make(chan struct{})
		hold, release := framedBarrier(t)
		var pulse atomic.Bool
		r.Register("daemon", "worker_heartbeat", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
			close(entered)
			select {
			case <-hold:
				pulse.Store(true)
				return json.RawMessage("true"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		r.Register("daemon", "worker_deregister", func(context.Context, json.RawMessage) (json.RawMessage, error) {
			pulse.Store(false)
			close(deregistered)
			return json.RawMessage("true"), nil
		})
		s := startFramedTestSession(t, r, nil)
		s.send(framedRequest("daemon", "worker_heartbeat", "abandoned-wait", nil))
		awaitFramedSignal(t, entered, "heartbeat entering")
		// The host can abandon its response wait without sending a cancel frame.
		s.send(framedRequest("daemon", "worker_deregister", "deregister", nil))
		synctest.Wait()
		select {
		case <-deregistered:
			t.Fatal("deregister entered before the earlier heartbeat returned")
		default:
		}
		release()
		for _, id := range []string{"abandoned-wait", "deregister"} {
			if reply := s.response(); reply.RequestID != id || reply.Error != nil {
				t.Fatalf("response = %+v, want %s", reply, id)
			}
		}
		if pulse.Load() {
			t.Fatal("heartbeat recreated the deregistered pulse")
		}
	})
}

func TestServerGateRefusalsDoNotCreateBarriers(t *testing.T) {
	r := NewRegistry()
	hold, release := framedBarrier(t)
	entered := make(chan struct{})
	gates := gatesEvaluateHandler(nil)
	r.Register("gates", "evaluate", func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
		if string(raw) != "null" {
			return gates(ctx, raw)
		}
		close(entered)
		select {
		case <-hold:
			return json.RawMessage("true"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	s := startFramedTestSession(t, r, nil)
	s.send(framedRequest("gates", "evaluate", "held", nil))
	awaitFramedSignal(t, entered, "held evaluation entering")
	s.send(framedRequest("gates", "evaluate", "unknown", map[string]any{"gate_name": "missing"}))
	s.send(framedRequest("gates", "evaluate", "malformed", map[string]any{"gate_name": 7}))
	s.send(framedRequest("plugin", transport.MethodPing, "independent", nil))
	seen := make(map[string]bool)
	for range 3 {
		reply := s.response()
		if seen[reply.RequestID] {
			t.Fatalf("duplicate reply: %+v", reply)
		}
		seen[reply.RequestID] = true
		switch reply.RequestID {
		case "unknown", "malformed":
			if reply.Error == nil || reply.Error.Code != transport.ProtocolCodeInvalid {
				t.Fatalf("gate refusal = %+v", reply)
			}
			if reply.RequestID == "unknown" && reply.Error.Details["error_kind"] != "gate_not_found" {
				t.Fatalf("unknown gate refusal = %+v", reply.Error)
			}
		case "independent":
			if reply.Error != nil {
				t.Fatalf("independent reply: %+v", reply)
			}
		default:
			t.Fatalf("unexpected reply: %+v", reply)
		}
	}
	release()
	if reply := s.response(); reply.RequestID != "held" || reply.Error != nil {
		t.Fatalf("held reply: %+v", reply)
	}
}

func TestVerificationReservesRenewalCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := NewRegistry()
		hold, release := framedBarrier(t)
		entered := make(chan struct{}, maxConcurrentRequests)
		registry.Register("gates", "evaluate", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
			if err := checkGateAdmission(ctx, 75*time.Minute); err != nil {
				return nil, err
			}
			entered <- struct{}{}
			select {
			case <-hold:
				return json.RawMessage("true"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		registry.Register("daemon", "worker_renew", func(context.Context, json.RawMessage) (json.RawMessage, error) { return json.RawMessage("true"), nil })
		session := startFramedTestSession(t, registry, nil)
		send := func(id string, limit time.Duration) {
			req := framedRequest("gates", "evaluate", id, map[string]string{"gate_name": "verification", "evidence_json": "{}"})
			req.Deadline = timefmt.Format(time.Now().Add(limit))
			session.send(req)
		}
		busy := func(id string) {
			reply := session.response()
			if reply.RequestID != id || reply.Error == nil || reply.Error.Code != "RESOURCE_EXHAUSTED" || reply.Error.ErrorKind() != transport.GateAdmissionBusy {
				t.Fatalf("expected prelaunch refusal for %s: %+v", id, reply)
			}
		}
		send("short", 75*time.Minute)
		busy("short")
		for i := range maxConcurrentRequests - 1 {
			send(fmt.Sprint(i), 77*time.Minute)
			requireFramedEvent(t, entered, "gate entered")
		}
		send("excess", 77*time.Minute)
		busy("excess")
		session.send(orderedWorkerRequest("renew", "live"))
		if reply := session.response(); reply.RequestID != "renew" || reply.Error != nil {
			t.Fatalf("renewal blocked: %+v", reply)
		}
		time.Sleep(65 * time.Minute) // synctest advances virtual time only
		release()
		for range maxConcurrentRequests - 1 {
			if reply := session.response(); reply.Error != nil {
				t.Fatalf("premature deadline: %+v", reply)
			}
		}
		if len(entered) != 0 {
			t.Fatal("refused gate ran")
		}
	})
}

// holdShortReplyWriter forwards every frame write and, after forwarding the
// reply for request "short", blocks until the test releases it. Holding the
// write keeps the finished request's completion report pending, exposing any
// capacity that is only released when completion is reported rather than when
// the handler returns.
type holdShortReplyWriter struct {
	inner   io.Writer
	release <-chan struct{}
	frame   []byte
	held    bool
}

func (w *holdShortReplyWriter) Write(p []byte) (int, error) {
	n, err := w.inner.Write(p)
	if err != nil {
		return n, err
	}
	w.frame = append(w.frame, p...)
	for {
		newline := bytes.IndexByte(w.frame, '\n')
		if newline < 0 {
			break
		}
		line := w.frame[:newline]
		w.frame = w.frame[newline+1:]
		if !w.held && isShortReply(line) {
			w.held = true
			<-w.release
		}
	}
	return n, nil
}

func isShortReply(line []byte) bool {
	var envelope struct {
		Type      string `json:"type"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(line, &envelope); err != nil {
		return false
	}
	return envelope.Type == transport.TypeResponse && envelope.RequestID == "short"
}

func TestFinishedVerificationReleasesReservedCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := NewRegistry()
		hold, release := framedBarrier(t)
		entered := make(chan struct{}, maxConcurrentRequests)
		registry.Register("gates", "evaluate", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
			if err := checkGateAdmission(ctx, 75*time.Minute); err != nil {
				return nil, err
			}
			entered <- struct{}{}
			select {
			case <-hold:
				return json.RawMessage("true"), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		writerHeld := make(chan struct{})
		releaseWriter := sync.OnceFunc(func() { close(writerHeld) })
		wrap := func(out io.Writer) io.Writer {
			return &holdShortReplyWriter{inner: out, release: writerHeld}
		}
		session := startFramedTestSession(t, registry, wrap)
		// Registered after the session so this releases before its cleanup waits
		// for the writer goroutine to drain.
		t.Cleanup(releaseWriter)
		send := func(id string, limit time.Duration) {
			req := framedRequest("gates", "evaluate", id, map[string]string{"gate_name": "verification", "evidence_json": "{}"})
			req.Deadline = timefmt.Format(time.Now().Add(limit))
			session.send(req)
		}
		send("short", 75*time.Minute)
		short := session.response()
		if short.RequestID != "short" || short.Error == nil || short.Error.Code != "RESOURCE_EXHAUSTED" || short.Error.ErrorKind() != transport.GateAdmissionBusy {
			t.Fatalf("expected prelaunch refusal for short: %+v", short)
		}
		// The short reply is on the wire now, but its completion report is held.
		for i := range maxConcurrentRequests - 1 {
			send(fmt.Sprint(i), 77*time.Minute)
			requireFramedEvent(t, entered, "gate entered")
		}
		releaseWriter()
		release()
		for i := range maxConcurrentRequests - 1 {
			if reply := session.response(); reply.Error != nil {
				t.Fatalf("handler %d refused: %+v", i, reply)
			}
		}
	})
}
