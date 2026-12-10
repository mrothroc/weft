package plugin

import (
	"context"
	"errors"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"
)

type crashAfterContextDone struct {
	*os.File
	ctx    context.Context
	cancel context.CancelFunc
	ioErr  error
}

func (w *crashAfterContextDone) Write(data []byte) (int, error) {
	n, err := w.File.Write(data)
	w.ioErr = err
	if w.cancel != nil {
		w.cancel()
	}
	<-w.ctx.Done()
	return n, err
}

func TestRecoverableCrashLatchesAfterContextDone(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancelled", true: "deadline"}[expired], func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Close() }()
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			if expired {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
			}
			defer cancel()
			pipe := &crashAfterContextDone{File: writer, ctx: ctx}
			if !expired {
				pipe.cancel = cancel
			}
			raw := NewStdioTransport("unused")
			raw.stdin = pipe
			rt := NewRecoverableTransport("unused", DefaultRecoveryConfig())
			rt.transport = raw
			_, err = rt.Send(ctx, cancelRequest("echo"))
			if !errors.Is(pipe.ioErr, syscall.EPIPE) || ctx.Err() == nil || !isPluginCrash(err) {
				t.Fatalf("fixture did not detect crash after context done: io=%v ctx=%v result=%v", pipe.ioErr, ctx.Err(), err)
			}
			rt.mu.Lock()
			failed, retained := rt.failed, rt.transport
			rt.mu.Unlock()
			if !failed || retained != nil {
				t.Errorf("done-context crash was not latched: failed=%t dead transport retained=%t", failed, retained == raw)
			}
			if _, err := rt.Send(context.Background(), cancelRequest("next")); !isPluginCrash(err) {
				t.Errorf("failed instance accepted another request: %v", err)
			}
			if rt.CurrentTransport() != nil || rt.ActiveRequests() != 0 {
				t.Error("dead transport was reused or active accounting leaked")
			}
		})
	}
}

func TestRecoverableCrashLatchHandoff(t *testing.T) {
	for _, replacement := range []bool{false, true} {
		t.Run(map[bool]string{false: "same-instance", true: "replacement"}[replacement], func(t *testing.T) {
			observed := NewStdioTransport("unused")
			rt := NewRecoverableTransport("unused", DefaultRecoveryConfig())
			rt.transport = observed
			rt.mu.Lock()
			var once sync.Once
			release := func() { once.Do(rt.mu.Unlock) }
			defer release()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			result := make(chan error, 1)
			go func() { _, err := rt.handleCrash(ctx, observed); result <- err }()
			if err := awaitCancellation(t, result, release); !isPluginCrash(err) {
				t.Error(err)
			}
			if _, err := observed.Send(context.Background(), cancelRequest("late")); !isPluginCrash(err) {
				t.Errorf("crashed instance accepted admission before wrapper latch: %v", err)
			}
			// The owner can wait for the cancelled caller, then release: cleanup
			// must not require that caller to keep waiting on this same mutex.
			var fresh *StdioTransport
			if replacement {
				fresh = NewStdioTransport("replacement")
				rt.transport = fresh
			}
			release()
			rt.mu.Lock()
			failed, retained := rt.failed, rt.transport
			rt.mu.Unlock()
			if replacement {
				if failed || retained != fresh {
					t.Error("old crash poisoned the replacement instance")
				}
			} else if !failed || retained != nil {
				t.Error("deferred crash latch was lost when the owner unlocked")
			}
			observed.mu.Lock()
			retired := observed.terminalErr != nil
			observed.mu.Unlock()
			if !retired {
				t.Error("crashed stream remained usable during latch handoff")
			}
		})
	}
}
