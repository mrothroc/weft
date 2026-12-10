package plugin

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type privateDiagnosticEntryContext struct {
	context.Context
	entered chan struct{}
	proceed chan struct{}
}

func (c privateDiagnosticEntryContext) Value(key any) any {
	if _, ok := key.(privateDiagnosticsKey); ok {
		close(c.entered)
		<-c.proceed
	}
	return c.Context.Value(key)
}

func TestPrivateDiagnosticsCountsActiveBeforeLatch(t *testing.T) {
	// Privacy selection can wait for the wrapper lock. Preserve the existing
	// heartbeat contract: Send is already active before that first lock.
	ctx := privateDiagnosticEntryContext{
		Context: WithPrivateDiagnostics(context.Background()),
		entered: make(chan struct{}), proceed: make(chan struct{}),
	}
	rt := NewRecoverableTransport(filepath.Join(t.TempDir(), "missing-fixture"), DefaultRecoveryConfig())
	finished := make(chan struct{})
	go func() {
		_, _ = rt.Send(ctx, &Request{Type: TypeRequest, Component: "fixture", Method: "public"})
		close(finished)
	}()
	<-ctx.entered
	if rt.ActiveRequests() != 1 {
		t.Error("private Send entered its latch before counting active work")
	}
	close(ctx.proceed)
	<-finished
	if rt.ActiveRequests() != 0 {
		t.Fatal("failed startup retained active work")
	}
}

func TestPrivateDiagnosticsRecovery(t *testing.T) {
	for _, prestart := range []bool{false, true} {
		t.Run(map[bool]string{false: "lazy", true: "prestart"}[prestart], func(t *testing.T) {
			seed, _, _ := privateDiagnosticFixture(t)
			rt := NewRecoverableTransport(seed.cmd.Path, RecoveryConfig{RequestTimeout: 5 * time.Second}, seed.cmd.Args[1:]...)
			rt.SetEnv("HOME", os.Getenv("HOME"))
			rt.SetEnv("WEFT_HOME", os.Getenv("WEFT_HOME"))
			rt.SetEnv("PRIVATE_DIAGNOSTICS_STARTUP", "1")
			t.Cleanup(func() { _ = rt.Close() })
			if prestart {
				enablePrivateDiagnosticsForTest(t, rt)
				if err := rt.StartForHandshake(); err != nil {
					t.Fatal(err)
				}
				if _, err := Handshake(rt.CurrentTransport(), slog.New(slog.NewTextHandler(io.Discard, nil))); err != nil {
					t.Fatal(err)
				}
				rt.StartReadLoop()
			}
			output := &privateDiagnosticSink{}
			ctx := WithPrivateDiagnostics(WithProgress(context.Background(), func(s string) { _, _ = output.Write([]byte(s)) }))
			if _, err := privateDiagnosticRequest(t, rt, ctx, "flush"); err != nil {
				t.Fatal(err)
			}
			first := rt.CurrentTransport()
			if err := rt.restartIdle(); err != nil {
				t.Fatal(err)
			}
			if rt.CurrentTransport() == first {
				t.Fatal("idle replacement was not reached")
			}
			assertPrivateDiagnosticOutput(t, string(first.Stderr()))
			// Ordinary calls and idle replacements inherit the instance policy.
			if _, err := privateDiagnosticRequest(t, rt, context.Background(), "flush"); err != nil {
				t.Fatal(err)
			}
			second := rt.CurrentTransport()
			rt.markFailed()
			rt.mu.Lock()
			rt.failedAt = time.Now().Add(-2 * time.Hour)
			rt.mu.Unlock()
			assertPrivateDiagnosticOutput(t, string(second.Stderr()))
			// Cooldown replacement handshakes before the ordinary Send; the latch
			// must precede that Start, not just the underlying private Send.
			if _, err := privateDiagnosticRequest(t, rt, context.Background(), "flush"); err != nil {
				t.Fatal(err)
			}
			third := rt.CurrentTransport()
			if third == second {
				t.Fatal("cooldown replacement was not reached")
			}
			_ = rt.Close()
			assertPrivateDiagnosticOutput(t, output.String()+string(third.Stderr()))
			if output.String() == "" {
				t.Fatal("safe recovery progress was not reached")
			}
		})
	}
}
