package pluginserver

import (
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/transport"
)

const framedTestLimit = 6 * time.Second

type framedTestSession struct {
	t      *testing.T
	cancel context.CancelFunc
	input  *io.PipeWriter
	writer *transport.Writer
	lines  chan []byte
	done   chan error
}

func startFramedTestSession(t *testing.T, registry *Registry, wrap func(io.Writer) io.Writer) *framedTestSession {
	t.Helper()
	in, input := io.Pipe()
	output, out := io.Pipe()
	ctx, cancel := context.WithCancel(t.Context())
	s := &framedTestSession{t: t, cancel: cancel, input: input, writer: transport.NewWriter(input), lines: make(chan []byte, 32), done: make(chan error, 1)}
	var writer io.Writer = out
	if wrap != nil {
		writer = wrap(out)
	}
	go func() {
		err := NewServer("fixture", "test", nil, registry).Serve(ctx, in, writer)
		_ = out.Close()
		_ = in.Close()
		s.done <- err
		close(s.done)
	}()
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		defer close(s.lines)
		reader := transport.NewReader(output)
		for {
			line, err := reader.ReadFrame()
			if err != nil {
				return
			}
			select {
			case s.lines <- line:
			case <-ctx.Done():
				return
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = input.Close()
		_ = in.Close()
		_ = output.Close()
		_ = out.Close()
		select {
		case <-s.done:
		case <-time.After(framedTestLimit):
			t.Error("server did not stop during cleanup")
		}
		<-readerDone
	})
	s.send(transport.InitMessage{Type: transport.TypeInit})
	var init transport.InitResponse
	s.read(&init)
	if init.Type != transport.TypeInitResponse {
		t.Fatalf("init = %+v", init)
	}
	return s
}

func (s *framedTestSession) write(frame any) <-chan error {
	done := make(chan error, 1)
	go func() { done <- s.writer.WriteFrame(frame) }()
	return done
}

func (s *framedTestSession) send(frame any) {
	s.t.Helper()
	if err := requireFramedEvent(s.t, s.write(frame), "writing request frame"); err != nil {
		s.t.Fatal(err)
	}
}

func (s *framedTestSession) read(target any) {
	s.t.Helper()
	line := requireFramedEvent(s.t, s.lines, "response frame")
	if err := json.Unmarshal(line, target); err != nil {
		s.t.Fatalf("decode response: %v", err)
	}
}

func (s *framedTestSession) response() transport.Response {
	s.t.Helper()
	var response transport.Response
	s.read(&response)
	if response.Type != transport.TypeResponse {
		s.t.Fatalf("unexpected response type %q", response.Type)
	}
	return response
}

func awaitFramedSignal(t *testing.T, ch <-chan struct{}, description string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(framedTestLimit):
		t.Fatalf("timed out waiting for %s", description)
	}
}

func requireFramedEvent[T any](t *testing.T, ch <-chan T, description string) T {
	t.Helper()
	select {
	case value, ok := <-ch:
		if !ok {
			t.Fatalf("closed channel waiting for %s", description)
		}
		return value
	case <-time.After(framedTestLimit):
		t.Fatalf("timed out waiting for %s", description)
		var zero T
		return zero
	}
}

func framedRequest(component, method, id string, params any) transport.Request {
	raw, err := json.Marshal(params)
	if err != nil {
		panic(err)
	}
	return transport.Request{Type: transport.TypeRequest, Component: component, Method: method, RequestID: id, Params: raw}
}

func framedBarrier(t *testing.T) (chan struct{}, func()) {
	t.Helper()
	ch := make(chan struct{})
	release := sync.OnceFunc(func() { close(ch) })
	t.Cleanup(release)
	return ch, release
}
