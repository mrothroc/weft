package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// TestRecoveryRequestTimeout_DerivedFromDeclaredToolTimeouts pins the one rule
// that derives a plugin's per-request stdio backstop from its manifest: the
// maximum declared tool timeout plus a 60s grace margin, floored at the host
// default (DefaultRecoveryConfig().RequestTimeout, today 10m). Plugins that
// declare no usable timeout keep the floor.
func TestRecoveryRequestTimeout_DerivedFromDeclaredToolTimeouts(t *testing.T) {
	floor := DefaultRecoveryConfig().RequestTimeout
	if floor != 10*time.Minute {
		t.Fatalf("precondition: DefaultRecoveryConfig().RequestTimeout = %v, want 10m", floor)
	}

	tools := func(specs ...string) *Manifest {
		m := &Manifest{Name: "p", Bundle: &Bundle{}}
		for i, s := range specs {
			m.Bundle.Tools = append(m.Bundle.Tools, BundleTool{
				Name:    string(rune('a' + i)),
				Timeout: s,
			})
		}
		return m
	}

	cases := []struct {
		name string
		m    *Manifest
		want time.Duration
	}{
		{"nil manifest keeps the floor", nil, floor},
		{"no bundle keeps the floor", &Manifest{Name: "p"}, floor},
		{"empty bundle keeps the floor", &Manifest{Name: "p", Bundle: &Bundle{}}, floor},
		{"no declared timeouts keeps the floor", tools("", "", ""), floor},
		{"35m declaration gives 36m (35m + 60s grace)", tools("35m"), 36 * time.Minute},
		{"9m declaration is raised to the 10m floor (9m + 60s == floor)", tools("9m"), floor},
		{"8m declaration is raised to the 10m floor", tools("8m"), floor},
		{"max of several declared timeouts wins", tools("30s", "35m", "5m"), 36 * time.Minute},
		{"unparsable value is ignored", tools("not-a-duration"), floor},
		{"non-positive value is ignored", tools("0s", "-5m"), floor},
		{"unparsable value alongside a valid one uses the valid one", tools("bogus", "35m"), 36 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := RecoveryRequestTimeout(tc.m); got != tc.want {
				t.Fatalf("RecoveryRequestTimeout() = %v, want %v", got, tc.want)
			}
		})
	}
}

// slowResponderScript writes a fake plugin that answers exactly one request
// after $PLUGIN_SLOW_SECONDS. It mirrors the shell-script plugins the other
// recovery tests use (no compiled binary, no real 35m wait).
func slowResponderScript(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "slow-responder")
	content := `#!/bin/sh
read _line
sleep "$PLUGIN_SLOW_SECONDS"
printf '{"type":"response","request_id":"slow-req-1","result":{}}\n'
`
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	return script
}

func slowSendRequest() *Request {
	return &Request{Type: TypeRequest, Component: "gates", Method: "evaluate", RequestID: "slow-req-1"}
}

type backstopClock struct {
	mu      sync.Mutex
	now     time.Duration
	timeout time.Duration
	ctx     context.Context
	expire  context.CancelCauseFunc
}

func (c *backstopClock) withTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	ctx, cancel := context.WithCancelCause(parent)
	c.timeout, c.expire = timeout, cancel
	// Restore progress outside the wrapper that hides cancelCtx's fast path.
	c.ctx = WithProgress(controlledBudgetContext{ctx}, ProgressFromContext(parent))
	return c.ctx, func() { cancel(context.Canceled) }
}

func (c *backstopClock) advance(t *testing.T, now, timeout time.Duration) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ctx == nil || c.timeout != timeout || now < c.now {
		t.Fatalf("invalid budget advance: context=%v timeout=%s want=%s now=%s next=%s", c.ctx, c.timeout, timeout, c.now, now)
	}
	c.now = now
	if now >= c.timeout {
		c.expire(context.DeadlineExceeded)
	} else if err := c.ctx.Err(); err != nil {
		t.Fatalf("budget expired at logical %s before %s: %v", now, c.timeout, err)
	}
}

type backstopResult struct {
	response *Response
	err      error
}

func awaitBackstopSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(cancellationWatchdog):
		t.Fatal("backstop fixture did not reach barrier")
	}
}

func awaitBackstopResult(t *testing.T, result <-chan backstopResult) backstopResult {
	t.Helper()
	select {
	case got := <-result:
		return got
	case <-time.After(cancellationWatchdog):
		t.Fatal("backstop Send did not return")
		return backstopResult{}
	}
}

// The control pipe gates the answer; stdin EOF ends the process only at teardown.
func gatedBackstopTransport(t *testing.T, timeout time.Duration) (*RecoverableTransport, func()) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "gated-responder")
	content := `#!/bin/sh
read _line || exit 0
printf '{"type":"progress","request_id":"slow-req-1","message":"received"}\n'
read _release <&3 || exit 0
printf '{"type":"progress","request_id":"slow-req-1","message":"answer"}\n'
printf '{"type":"response","request_id":"slow-req-1","result":{}}\n'
while read _line; do :; done
`
	if err := os.WriteFile(script, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
	gate, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	raw := NewStdioTransport(script)
	raw.cmd.ExtraFiles = []*os.File{gate}
	rt := NewRecoverableTransport(script, RecoveryConfig{RequestTimeout: timeout})
	rt.transport = raw
	t.Cleanup(func() {
		_ = gate.Close()
		_ = release.Close()
		_ = raw.Close()
	})
	if err := raw.Start(); err != nil {
		t.Fatal(err)
	}
	_ = gate.Close()
	raw.StartReadLoop()
	return rt, func() {
		t.Helper()
		if _, err := release.Write([]byte("answer\n")); err != nil {
			t.Fatal(err)
		}
	}
}

// Logical time orders D and the budget; progress barriers prove the real request
// is pending while the fixture and the host reader are independently withheld.
func TestRecoverable_BackstopGatesSendAtScaledDurations(t *testing.T) {
	const answerAfter = 500 * time.Millisecond
	for _, tc := range []struct {
		name    string
		timeout time.Duration
	}{
		{"backstop above D admits the answer", 800 * time.Millisecond},
		{"backstop below D times the request out", 100 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt, releaseAnswer := gatedBackstopTransport(t, tc.timeout)
			raw := rt.CurrentTransport()
			clock := &backstopClock{}
			rt.timeoutContext = clock.withTimeout
			received, readerPaused, readerRelease := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var once sync.Once
			releaseReader := func() { once.Do(func() { close(readerRelease) }) }
			t.Cleanup(releaseReader)
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			ctx = WithProgress(ctx, func(message string) {
				switch message {
				case "received":
					close(received)
				case "answer":
					close(readerPaused)
					<-readerRelease
				}
			})
			result := make(chan backstopResult, 1)
			go func() {
				resp, err := rt.Send(ctx, slowSendRequest())
				result <- backstopResult{resp, err}
			}()
			awaitBackstopSignal(t, received)
			raw.mu.Lock()
			pending := len(raw.pending)
			raw.mu.Unlock()
			if pending != 1 {
				t.Fatalf("pending requests = %d, want 1 behind the answer gate", pending)
			}
			select {
			case got := <-result:
				t.Fatalf("Send returned before answer release or expiry: %v", got.err)
			case <-readerPaused:
				t.Fatal("fixture answered before release")
			default:
			}

			if tc.timeout < answerAfter {
				clock.advance(t, tc.timeout, tc.timeout)
				got := awaitBackstopResult(t, result)
				var pe *ProtocolError
				if !errors.As(got.err, &pe) || pe.Code != "TIMEOUT" || got.response != nil {
					t.Fatalf("Send = (%v, %v), want ProtocolError TIMEOUT", got.response, got.err)
				}
				raw.mu.Lock()
				exited := raw.exited
				raw.mu.Unlock()
				if exited || !processAlive(raw.cmd.Process) {
					t.Fatal("fixture exited before timeout classification completed")
				}
				select {
				case <-readerPaused:
					t.Fatal("below-D fixture answered while its gate was closed")
				default:
				}
				return
			}

			clock.advance(t, answerAfter, tc.timeout)
			releaseAnswer()
			awaitBackstopSignal(t, readerPaused)
			// This releasable reader delay models scheduling independently of D.
			select {
			case got := <-result:
				t.Fatalf("Send returned while its reader was paused: %v", got.err)
			default:
			}
			if _, ok := clock.ctx.Deadline(); ok {
				t.Fatal("controlled budget leaked a wall-clock deadline")
			}
			if err := clock.ctx.Err(); err != nil {
				t.Fatalf("budget expired at logical %s before %s: %v", answerAfter, tc.timeout, err)
			}
			releaseReader()
			got := awaitBackstopResult(t, result)
			if got.err != nil || got.response == nil {
				t.Fatalf("Send with backstop above D = (%v, %v)", got.response, got.err)
			}
		})
	}
}

// TestRecoverable_DerivedBackstopAdmitsLongSend wires the derived value into a
// live transport: a manifest declaring a 35m tool timeout yields a backstop
// comfortably above the fake plugin's answer delay, so the Send survives. The
// real 35m is never waited; the derivation itself is asserted numerically in
// TestRecoveryRequestTimeout_DerivedFromDeclaredToolTimeouts.
func TestRecoverable_DerivedBackstopAdmitsLongSend(t *testing.T) {
	manifest := &Manifest{Name: "slow-plugin", Bundle: &Bundle{
		Tools: []BundleTool{{Name: "long-review", Timeout: "35m"}},
	}}
	backstop := RecoveryRequestTimeout(manifest)
	if backstop != 36*time.Minute {
		t.Fatalf("derived backstop = %v, want 36m", backstop)
	}

	script := slowResponderScript(t)
	rt := NewRecoverableTransport(script, RecoveryConfig{
		RequestTimeout: backstop,
		MaxRestarts:    0,
		BaseDelay:      10 * time.Millisecond,
	})
	t.Cleanup(func() { _ = rt.Close() })
	rt.SetEnv("PLUGIN_SLOW_SECONDS", "0.5")

	resp, err := rt.Send(context.Background(), slowSendRequest())
	if err != nil {
		t.Fatalf("Send with derived 36m backstop: %v", err)
	}
	if resp == nil {
		t.Fatal("Send returned a nil response with no error")
	}
}

// TestRecoverable_ShorterCallerContextWins proves AC2: a caller deadline
// shorter than the transport backstop still cancels the Send at the caller's
// deadline, unchanged. On the DeadlineExceeded path the underlying transport
// adds up to crashConfirmWindow (250ms) to disambiguate a crash from a slow
// plugin, so allow for that on top of the caller deadline — the point is that
// cancellation happens far before the 36m backstop, and before the plugin's
// answer.
func TestRecoverable_ShorterCallerContextWins(t *testing.T) {
	const (
		answerAfter     = 800 * time.Millisecond
		callerDeadline  = 120 * time.Millisecond
		allowedOverhead = 450 * time.Millisecond // crashConfirmWindow (250ms) + scheduling slack
	)

	script := slowResponderScript(t)
	rt := NewRecoverableTransport(script, RecoveryConfig{
		// Far longer than the caller deadline: the caller must win.
		RequestTimeout: 36 * time.Minute,
		MaxRestarts:    0,
		BaseDelay:      10 * time.Millisecond,
	})
	t.Cleanup(func() { _ = rt.Close() })
	rt.SetEnv("PLUGIN_SLOW_SECONDS", "0.8")

	ctx, cancel := context.WithTimeout(context.Background(), callerDeadline)
	defer cancel()

	start := time.Now()
	_, err := rt.Send(ctx, slowSendRequest())
	elapsed := time.Since(start)

	if err == nil {
		t.Fatal("expected the caller deadline to cancel the Send")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want context.DeadlineExceeded from the caller context", err)
	}
	if elapsed >= answerAfter {
		t.Fatalf("Send ran %v, at/after the fake plugin's %v answer delay; the caller deadline did not win", elapsed, answerAfter)
	}
	if elapsed > callerDeadline+allowedOverhead {
		t.Fatalf("Send ran %v, want cancellation near the %v caller deadline", elapsed, callerDeadline)
	}
}

// TestPluginManager_LoadDerivesBackstopFromManifest proves manager.Load wires
// the derived value (not a fixed 10m) into the plugin's RecoverableTransport.
func TestPluginManager_LoadDerivesBackstopFromManifest(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "plugin.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	pm := NewPluginManager()
	err := pm.Load([]DiscoveredPlugin{
		{
			Manifest: &Manifest{
				Name:      "long-tool-plugin",
				Version:   "1.0.0",
				Transport: "stdio",
				Binary:    script,
				Components: NewComponentMap(map[string]*Component{
					"gates": &Component{Enabled: true},
				}),
				Bundle: &Bundle{
					Tools: []BundleTool{{
						Name:    "long-review",
						Schema:  map[string]interface{}{"type": "object"},
						Timeout: "35m",
					}},
				},
			},
			Dir:    dir,
			Source: SourceProject,
		},
		{
			Manifest: &Manifest{
				Name:      "no-timeout-plugin",
				Version:   "1.0.0",
				Transport: "stdio",
				Binary:    script,
				Components: NewComponentMap(map[string]*Component{
					"gates": &Component{Enabled: true},
				}),
			},
			Dir:    dir,
			Source: SourceProject,
		},
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}

	cases := []struct {
		plugin string
		want   time.Duration
	}{
		{"long-tool-plugin", 36 * time.Minute},
		{"no-timeout-plugin", 10 * time.Minute},
	}
	for _, tc := range cases {
		t.Run(tc.plugin, func(t *testing.T) {
			mp, ok := pm.GetPlugin(tc.plugin)
			if !ok {
				t.Fatalf("plugin %q not loaded", tc.plugin)
			}
			rt, ok := mp.Transport.(*RecoverableTransport)
			if !ok {
				t.Fatalf("transport type = %T, want *RecoverableTransport", mp.Transport)
			}
			if got := rt.config.RequestTimeout; got != tc.want {
				t.Fatalf("transport RequestTimeout = %v, want %v", got, tc.want)
			}
		})
	}
}
