package pluginserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/synctest"

	coreplugin "wefthq.dev/weft/core/plugin"
	"wefthq.dev/weft/core/plugin/transport"
)

func TestServerBackpressureAtRequestLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const limit, waiting, total = 8, 8, 17
		registry := NewRegistry()
		session := startFramedTestSession(t, registry, nil)
		entered := make(chan int, total)
		releases := make([]chan struct{}, total)
		releasesDone := make([]func(), total)
		var active, maximum atomic.Int32
		for i := range releases {
			releases[i], releasesDone[i] = framedBarrier(t)
		}
		registry.Register("gates", "evaluate", func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			var index int
			if err := json.Unmarshal(raw, &index); err != nil {
				return nil, err
			}
			count := active.Add(1)
			defer active.Add(-1)
			for previous := maximum.Load(); count > previous && !maximum.CompareAndSwap(previous, count); previous = maximum.Load() {
			}
			entered <- index
			select {
			case <-releases[index]:
				return raw, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		for i := range limit {
			session.send(framedRequest("gates", "evaluate", strconv.Itoa(i), i))
			requireFramedEvent(t, entered, "a handler entering before capacity is full")
		}
		for i := limit; i < limit+waiting; i++ {
			session.send(framedRequest("gates", "evaluate", strconv.Itoa(i), i))
		}
		select {
		case index := <-entered:
			t.Fatalf("request %d entered while %d handlers were held", index, limit)
		default:
		}
		// The reader stops after admitting the eight waiting frames.
		next := session.write(framedRequest("gates", "evaluate", strconv.Itoa(total-1), total-1))
		synctest.Wait()
		select {
		case err := <-next:
			t.Fatalf("input read past the waiting limit: %v", err)
		default:
		}
		releasesDone[0]()
		got := requireFramedEvent(t, entered, "parked request entering after slot release")
		if got != limit {
			t.Fatalf("first parked request = %d, want %d", got, limit)
		}
		if err := requireFramedEvent(t, next, "reading the next queued request"); err != nil {
			t.Fatal(err)
		}
		for i := 1; i < total; i++ {
			releasesDone[i]()
		}
		seen := make(map[string]bool)
		for range total {
			r := session.response()
			if r.Error != nil || string(r.Result) != r.RequestID || seen[r.RequestID] {
				t.Fatalf("invalid or duplicate response: %+v", r)
			}
			seen[r.RequestID] = true
		}
		if got := maximum.Load(); got != limit {
			t.Fatalf("maximum active handlers = %d, want %d", got, limit)
		}
		session.send(framedRequest("plugin", transport.MethodPing, "after", nil))
		if r := session.response(); r.RequestID != "after" || r.Error != nil {
			t.Fatalf("connection did not survive saturation: %+v", r)
		}
	})
}

type splitFrameWriter struct {
	io.Writer
	active  atomic.Int32
	overlap atomic.Bool
}

func (w *splitFrameWriter) Write(p []byte) (int, error) {
	if w.active.Add(1) > 1 {
		w.overlap.Store(true)
	}
	defer w.active.Add(-1)
	half := len(p) / 2
	n, err := w.Writer.Write(p[:half])
	if err != nil {
		return n, err
	}
	m, err := w.Writer.Write(p[half:])
	return n + m, err
}

func TestServerConcurrentResponsesAreWholeFrames(t *testing.T) {
	t.Run("responses", func(t *testing.T) {
		const size = 8
		registry := NewRegistry()
		var output *splitFrameWriter
		session := startFramedTestSession(t, registry, func(w io.Writer) io.Writer {
			output = &splitFrameWriter{Writer: w}
			return output
		})
		entered := make(chan struct{}, size)
		released, release := framedBarrier(t)
		registry.Register("gates", "evaluate", func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			entered <- struct{}{}
			select {
			case <-released:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return raw, nil
		})
		registry.Register("docs", "get", func(ctx context.Context, raw json.RawMessage) (json.RawMessage, error) {
			entered <- struct{}{}
			select {
			case <-released:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			return nil, &transport.ProtocolError{Code: "REFUSED", Message: string(raw)}
		})
		for i := range size {
			component, method := "gates", "evaluate"
			if i%2 != 0 {
				component, method = "docs", "get"
			}
			session.send(framedRequest(component, method, strconv.Itoa(i), i))
		}
		for range size {
			requireFramedEvent(t, entered, "concurrent handler admission")
		}
		release()
		seen := make(map[int]bool)
		for range size {
			r := session.response()
			id, err := strconv.Atoi(r.RequestID)
			if err != nil || id < 0 || id >= size || seen[id] {
				t.Fatalf("unexpected response ID %q", r.RequestID)
			}
			seen[id] = true
			if id%2 == 0 {
				if r.Error != nil || string(r.Result) != r.RequestID {
					t.Fatalf("response %q = %+v", r.RequestID, r)
				}
			} else if r.Error == nil || r.Error.Code != "REFUSED" || r.Error.Message != r.RequestID {
				t.Fatalf("refusal %q = %+v", r.RequestID, r)
			}
		}
		if output.overlap.Load() {
			t.Fatal("underlying frame writes overlapped")
		}
	})

	t.Run("progress precedes own response", func(t *testing.T) {
		registry := NewRegistry()
		session := startFramedTestSession(t, registry, nil)
		released, release := framedBarrier(t)
		registry.Register("gates", "evaluate", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
			progress := coreplugin.ProgressFromContext(ctx)
			if progress == nil {
				return nil, fmt.Errorf("request has no progress emitter")
			}
			progress("started")
			select {
			case <-released:
				return json.RawMessage(`true`), nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		})
		session.send(framedRequest("gates", "evaluate", "progress", nil))
		var frame transport.Progress
		session.read(&frame)
		if frame.Type != transport.TypeProgress || frame.RequestID != "progress" || frame.Message != "started" {
			t.Fatalf("progress = %+v", frame)
		}
		session.send(framedRequest("plugin", transport.MethodPing, "other", nil))
		if r := session.response(); r.RequestID != "other" || r.Error != nil {
			t.Fatalf("interleaved response = %+v", r)
		}
		release()
		if r := session.response(); r.RequestID != "progress" || r.Error != nil {
			t.Fatalf("progress request response = %+v", r)
		}
	})
}
