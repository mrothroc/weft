package plugin

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"
)

type delayedCancellationDeadline struct {
	deadlineStdin
	started chan struct{}
	release chan struct{}
}

func (w *delayedCancellationDeadline) SetWriteDeadline(deadline time.Time) error {
	err := w.deadlineStdin.SetWriteDeadline(deadline)
	if !deadline.IsZero() && !deadline.After(time.Now()) {
		close(w.started)
		<-w.release
	}
	return err
}

func TestStdinCancellationCallbackJoined(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	saturated := &saturatingStdin{File: writer, full: make(chan struct{}), writeDone: make(chan struct{})}
	delayed := &delayedCancellationDeadline{deadlineStdin: saturated, started: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(delayed.release) }) }
	defer release()
	raw := NewStdioTransport("unused")
	raw.stdin = delayed
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := cancelRequest("echo")
	req.Params = append(append([]byte{'"'}, makePayload(2<<20)...), '"')
	result := make(chan error, 1)
	go func() { _, err := raw.Send(ctx, req); result <- err }()
	select {
	case <-saturated.full:
	case <-time.After(cancellationWatchdog):
		t.Fatal("pipe did not saturate")
	}
	cancel()
	select {
	case <-delayed.started:
	case <-time.After(cancellationWatchdog):
		t.Fatal("cancel callback did not start")
	}
	select {
	case <-saturated.writeDone:
	case <-time.After(cancellationWatchdog):
		t.Fatal("real pipe Write did not return")
	}
	gateCtx, stop := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer stop()
	if err := raw.writeMu.LockContext(gateCtx); err == nil {
		raw.writeMu.Unlock()
		t.Error("write gate released before cancellation callback joined")
	}
	release()
	if err := awaitCancellation(t, result, func() { _ = writer.Close() }); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

type faultyDeadlineStdin struct {
	deadlineStdin
	short       bool
	deadlineErr bool
}

func (w *faultyDeadlineStdin) Write(data []byte) (int, error) {
	if w.short {
		return 0, nil
	}
	return w.deadlineStdin.Write(data)
}

func (w *faultyDeadlineStdin) SetWriteDeadline(deadline time.Time) error {
	if w.deadlineErr {
		return os.ErrNoDeadline
	}
	return w.deadlineStdin.SetWriteDeadline(deadline)
}

func TestStdinFailedWriteRetiresStream(t *testing.T) {
	for _, operation := range []string{"short", "deadline"} {
		t.Run(operation, func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Close(); _ = writer.Close() }()
			raw := NewStdioTransport("unused")
			raw.stdin = &faultyDeadlineStdin{deadlineStdin: writer, short: operation == "short", deadlineErr: operation == "deadline"}
			ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
			defer cancel()
			_, err = raw.Send(ctx, cancelRequest("echo"))
			if err == nil || raw.terminalErr == nil {
				t.Fatalf("failed %s write did not retire stream: %v", operation, err)
			}
			if operation == "deadline" {
				var deadline *StdinDeadlineError
				if !errors.As(err, &deadline) {
					t.Errorf("deadline failure lost typed outcome: %v", err)
				}
			}
			data, err := io.ReadAll(reader)
			if err != nil || len(data) != 0 {
				t.Fatalf("failed write appended unexpected bytes: %q, %v", data, err)
			}
		})
	}
}

func TestStdinConfirmedCrashWinsCoincidentCancel(t *testing.T) {
	for _, wrapped := range []bool{false, true} {
		t.Run(map[bool]string{false: "stdio", true: "recoverable"}[wrapped], func(t *testing.T) {
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writer.Close() }()
			if err := reader.Close(); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			raw := NewStdioTransport("unused")
			raw.stdin = &crashAfterContextDone{File: writer, ctx: ctx, cancel: cancel}
			var sender pluginSender = raw
			if wrapped {
				rt := NewRecoverableTransport("unused", DefaultRecoveryConfig())
				rt.transport = raw
				sender = rt
			}
			_, err = sender.Send(ctx, cancelRequest("echo"))
			if !isPluginCrash(err) {
				t.Errorf("confirmed pipe crash masked by coincident cancel: %v", err)
			}
		})
	}
}

// A pipe deadline can fire before the context timer goroutine gets scheduled.
type delayedTimerContext struct {
	context.Context
	deadline time.Time
}

func (c delayedTimerContext) Deadline() (time.Time, bool) { return c.deadline, true }

func TestStdinDeadlineBeforeContextTimer(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Close(); _ = writer.Close() }()
	raw := NewStdioTransport("unused")
	raw.stdin = writer
	ctx := delayedTimerContext{Context: context.Background(), deadline: time.Now().Add(25 * time.Millisecond)}
	req := cancelRequest("echo")
	req.Params = append(append([]byte{'"'}, makePayload(2<<20)...), '"')
	_, err = raw.Send(ctx, req)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("physical deadline lost context identity before timer ran: %v", err)
	}
	rt := NewRecoverableTransport("unused", RecoveryConfig{RequestTimeout: 25 * time.Millisecond})
	err = requestError(context.Background(), ctx, context.DeadlineExceeded, rt.config.RequestTimeout, false)
	var protocol *ProtocolError
	if !errors.As(err, &protocol) || protocol.Code != "TIMEOUT" {
		t.Errorf("physical backstop lost TIMEOUT before timer ran: %v", err)
	}
	if err := requestError(ctx, ctx, context.DeadlineExceeded, rt.config.RequestTimeout, false); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("earlier caller deadline became backstop: %v", err)
	}
}
