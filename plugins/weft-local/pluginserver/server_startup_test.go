package pluginserver

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/internal/plugin/initdiag"
)

type initPhaseBuffer struct {
	mu     sync.Mutex
	buffer bytes.Buffer
}

func (b *initPhaseBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(data)
}
func (b *initPhaseBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buffer.String() }

type initBlockingWriter struct {
	phase   *initPhaseBuffer
	release chan struct{}
}

func (w initBlockingWriter) Write(data []byte) (int, error) { <-w.release; return w.phase.Write(data) }
func waitInitPhase(t *testing.T, b *initPhaseBuffer, name string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(b.String(), name) {
		if time.Now().After(deadline) {
			t.Fatalf("blocked %s phase missing: %s", name, b.String())
		}
		time.Sleep(time.Millisecond)
	}
}

func TestServerInitProgress(t *testing.T) {
	t.Parallel()
	var markers, output initPhaseBuffer
	r, w := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	release := make(chan struct{})
	var once sync.Once
	unblock := func() { once.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	s := NewServer("fixture", "dev", nil, NewRegistry())
	s.SetInitTrace(initdiag.NewTrace(&markers, nil))
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, r, initBlockingWriter{&output, release}) }()
	waitInitPhase(t, &markers, "server.init_read")
	if _, err := fmt.Fprintln(w, `{"type":"init","protocol_version":"1.0"}`); err != nil {
		t.Fatal(err)
	}
	waitInitPhase(t, &markers, "server.init_response_write")
	unblock()
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("server failed to finish")
	}
	if !strings.Contains(output.String(), `"type":"init_response"`) || strings.Contains(output.String(), initdiag.Prefix) {
		t.Fatalf("stdout init frame changed: %s", output.String())
	}
	c := initdiag.NewCollector(time.Now(), nil)
	for _, line := range strings.Split(markers.String(), "\n") {
		c.Observe(line)
	}
	if c.Snapshot().Truncated || c.Snapshot().State != "no_active_marker" {
		t.Fatalf("server phase pairing invalid: %s", markers.String())
	}
}
