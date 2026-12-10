package pluginserver

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/synctest"

	"wefthq.dev/weft/core/plugin/transport"
)

func TestServerShutdownDrainsHandlers(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		name := "EOF"
		if explicit {
			name = "shutdown frame"
		}
		t.Run(name, func(t *testing.T) {
			registry := NewRegistry()
			s := startFramedTestSession(t, registry, nil)
			released, release := framedBarrier(t)
			entered := make(chan struct{})
			exited := make(chan struct{})
			hook := make(chan error, 1)
			registry.SetShutdownHook(func(context.Context) error {
				select {
				case <-exited:
					hook <- nil
				default:
					hook <- errors.New("hook ran before handler exited")
				}
				return nil
			})
			registry.Register("fixture", "hold", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
				close(entered)
				defer close(exited)
				select {
				case <-released:
					return json.RawMessage(`true`), nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			})
			s.send(framedRequest("fixture", "hold", "held", nil))
			awaitFramedSignal(t, entered, "handler entry")
			if explicit {
				s.send(transport.ShutdownMessage{Type: transport.TypeShutdown})
			} else if err := s.input.Close(); err != nil {
				t.Fatal(err)
			}
			release()
			if r := s.response(); r.RequestID != "held" || r.Error != nil {
				t.Fatalf("drained response = %+v", r)
			}
			if err := requireFramedEvent(t, s.done, "server exit"); err != nil {
				t.Fatal(err)
			}
			if explicit {
				if err := requireFramedEvent(t, hook, "shutdown hook"); err != nil {
					t.Fatal(err)
				}
			}
			select {
			case <-hook:
				t.Fatal("unexpected extra shutdown hook")
			default:
			}
			if line, ok := <-s.lines; ok {
				t.Fatalf("frame after the final response: %s", line)
			}
		})
	}
}

func TestServerShutdownCancelsHandlers(t *testing.T) {
	for _, explicit := range []bool{true, false} {
		name := "parent cancellation"
		if explicit {
			name = "grace expired"
		}
		t.Run(name, func(t *testing.T) {
			registry := NewRegistry()
			s := startFramedTestSession(t, registry, nil)
			entered := make(chan struct{})
			cancelled := make(chan error, 1)
			hook := make(chan struct{}, 1)
			registry.SetShutdownHook(func(context.Context) error {
				hook <- struct{}{}
				return nil
			})
			registry.Register("fixture", "hold", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
				close(entered)
				<-ctx.Done()
				cancelled <- ctx.Err()
				return nil, ctx.Err()
			})
			s.send(framedRequest("fixture", "hold", "held", nil))
			awaitFramedSignal(t, entered, "handler entry")
			if explicit {
				s.send(transport.ShutdownMessage{Type: transport.TypeShutdown})
			} else {
				s.cancel()
			}
			if err := requireFramedEvent(t, cancelled, "handler cancellation"); !errors.Is(err, context.Canceled) {
				t.Fatalf("handler context error = %v", err)
			}
			err := requireFramedEvent(t, s.done, "server exit")
			if explicit {
				if err != nil {
					t.Fatal(err)
				}
				requireFramedEvent(t, hook, "shutdown hook")
			} else if !errors.Is(err, context.Canceled) {
				t.Fatalf("Serve = %v, want context cancellation", err)
			}
			select {
			case <-hook:
				t.Fatal("unexpected extra shutdown hook")
			default:
			}
		})
	}
}

type observedOutputPipe struct {
	*os.File
	blockingWrite chan struct{}
}

func (p observedOutputPipe) Write(data []byte) (int, error) {
	if len(data) > 1<<20 {
		close(p.blockingWrite)
	}
	return p.File.Write(data)
}

func TestServerShutdownInterruptsBlockedWriter(t *testing.T) {
	in, input, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(); _ = input.Close() })
	output, out, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = output.Close(); _ = out.Close() })
	started := make(chan struct{})
	registry := NewRegistry()
	registry.Register("fixture", "large", func(context.Context, json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`"` + strings.Repeat("x", 2<<20) + `"`), nil
	})
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		done <- NewServer("fixture", "test", nil, registry).Serve(ctx, in, observedOutputPipe{out, started})
	}()
	w, r := transport.NewWriter(input), transport.NewReader(output)
	if err := w.WriteFrame(transport.InitMessage{Type: transport.TypeInit}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ReadFrame(); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteFrame(framedRequest("fixture", "large", "held", nil)); err != nil {
		t.Fatal(err)
	}
	// The large frame cannot fit in the pipe. The read end stays open and idle.
	awaitFramedSignal(t, started, "blocked write entry")
	cancel()
	if err := requireFramedEvent(t, done, "interrupting the blocked output pipe"); err == nil {
		t.Fatal("blocked response was reported as a clean shutdown")
	}
}
func TestServerShutdownSealsLateResponses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		registry := NewRegistry()
		session := startFramedTestSession(t, registry, nil)
		released, release := framedBarrier(t)
		entered, cancelled, exited := make(chan struct{}), make(chan struct{}), make(chan struct{})
		registry.Register("fixture", "hold", func(ctx context.Context, _ json.RawMessage) (json.RawMessage, error) {
			close(entered)
			defer close(exited)
			<-ctx.Done()
			close(cancelled)
			<-released
			return json.RawMessage(`true`), nil
		})
		hook := make(chan struct{}, 1)
		registry.SetShutdownHook(func(context.Context) error { hook <- struct{}{}; return nil })
		session.send(framedRequest("fixture", "hold", "held", nil))
		awaitFramedSignal(t, entered, "handler entry")
		session.send(transport.ShutdownMessage{Type: transport.TypeShutdown})
		awaitFramedSignal(t, cancelled, "forced handler cancellation")
		if err := requireFramedEvent(t, session.done, "bounded server retirement"); !errors.Is(err, ErrDrainUnconfirmed) {
			t.Fatalf("uncooperative handler shutdown = %v", err)
		}
		release()
		awaitFramedSignal(t, exited, "late handler return")
		synctest.Wait()
		select {
		case <-hook:
			t.Fatal("shutdown hook ran beside an unjoined handler")
		default:
		}
		if line, ok := <-session.lines; ok {
			t.Fatalf("late handler returned a frame after shutdown: %s", line)
		}
	})
}

func TestShutdownHookTimeoutWithinHostGrace(t *testing.T) {
	t.Parallel()
	if shutdownHookTimeout <= 0 {
		t.Fatalf("shutdownHookTimeout must be positive, got %s", shutdownHookTimeout)
	}
	if shutdownHookTimeout >= transport.DefaultShutdownTimeout {
		t.Fatalf("shutdownHookTimeout must be less than host shutdown grace: hook=%s host=%s", shutdownHookTimeout, transport.DefaultShutdownTimeout)
	}
}
