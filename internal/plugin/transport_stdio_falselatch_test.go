package plugin

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// This file is the regression suite for the production false-latch incident
// (2026-06-11): a healthy, handshake-succeeded stdio plugin was declared
// "crashed after 3 restart attempts" before the first tool call, with the
// "dead" child process leaked and no recovery path.
//
// Root cause chain (all reproduced below):
//  1. The plugin answered plugin.ping with a well-formed protocol ERROR
//     response (COMPONENT_NOT_AVAILABLE — it had no ping handler). The
//     heartbeat counted any Send error as a miss, including an error
//     response that proves the plugin is alive and speaking the protocol.
//  2. consecutiveMisses was never reset after the unhealthy hook fired, so
//     after the first restart every single miss triggered another restart.
//  3. restartIdle respawned the child without an init handshake, so a
//     protocol-correct plugin could never serve again after a restart.
//  4. Exhausting MaxRestarts latched `failed` permanently and leaked the
//     still-running child.

// pingRejectingPlugin mirrors the cloud plugin protocol loop at the time
// of the incident: init is answered correctly, component requests are served,
// but plugin.ping gets an immediate COMPONENT_NOT_AVAILABLE error response
// because no "plugin" component handler is registered.
const pingRejectingPlugin = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg["type"] {
		case "init":
			resp := map[string]any{
				"type":             "init_response",
				"name":             "ping-rejecting",
				"version":          "1.0.0",
				"components":       []string{"meta"},
				"protocol_version": "1.0",
			}
			data, _ := json.Marshal(resp)
			fmt.Fprintln(os.Stdout, string(data))
		case "request":
			if msg["method"] == "plugin.ping" {
				resp := map[string]any{
					"type":       "response",
					"request_id": msg["request_id"],
					"error": map[string]any{
						"code":    "COMPONENT_NOT_AVAILABLE",
						"message": "component \"plugin\" is not available",
					},
				}
				data, _ := json.Marshal(resp)
				fmt.Fprintln(os.Stdout, string(data))
				continue
			}
			resp := map[string]any{
				"type":       "response",
				"request_id": msg["request_id"],
				"result":     map[string]bool{"ok": true},
			}
			data, _ := json.Marshal(resp)
			fmt.Fprintln(os.Stdout, string(data))
		case "shutdown":
			return
		}
	}
}
`

// strictInitPlugin requires the init handshake before serving anything, like
// the real weft-local pluginserver (Serve reads the init frame first and
// errors out otherwise). A restart that skips the handshake leaves this
// plugin unable to serve.
const strictInitPlugin = `package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)

func main() {
	scanner := bufio.NewScanner(os.Stdin)
	if !scanner.Scan() {
		return
	}
	var first map[string]any
	if err := json.Unmarshal(scanner.Bytes(), &first); err != nil {
		os.Exit(2)
	}
	if first["type"] != "init" {
		os.Exit(2)
	}
	initResp := map[string]any{
		"type":             "init_response",
		"name":             "strict-init",
		"version":          "1.0.0",
		"components":       []string{"meta"},
		"protocol_version": "1.0",
	}
	data, _ := json.Marshal(initResp)
	fmt.Fprintln(os.Stdout, string(data))

	for scanner.Scan() {
		var msg map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &msg); err != nil {
			continue
		}
		switch msg["type"] {
		case "request":
			resp := map[string]any{
				"type":       "response",
				"request_id": msg["request_id"],
				"result":     map[string]bool{"ok": true},
			}
			data, _ := json.Marshal(resp)
			fmt.Fprintln(os.Stdout, string(data))
		case "shutdown":
			return
		}
	}
}
`

// bootRecoverable starts rt and performs the manager.Activate boot sequence
// (StartForHandshake -> Handshake -> StartReadLoop).
func bootRecoverable(t *testing.T, rt *RecoverableTransport) {
	t.Helper()
	if err := rt.StartForHandshake(); err != nil {
		t.Fatalf("start: %v", err)
	}
	if _, err := ExchangeHandshake(rt.CurrentTransport(), slog.Default(), 5*time.Second); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	rt.StartReadLoop()
}

// TestLifecycle_PingErrorResponseDoesNotFalseLatch is the direct regression
// test for the incident: full production wiring (RecoverableTransport +
// IdleRestartPolicy + HeartbeatDispatcher) against a healthy plugin whose
// only flaw is answering plugin.ping with an error response. The plugin must
// NOT be restarted or latched failed, and the first tool call must succeed
// instead of returning "plugin has crashed after N restart attempts" after 0s.
func TestLifecycle_PingErrorResponseDoesNotFalseLatch(t *testing.T) {
	binary := buildLifecyclePlugin(t, pingRejectingPlugin)
	rt := NewRecoverableTransport(binary, RecoveryConfig{
		RequestTimeout: 5 * time.Second,
		MaxRestarts:    3,
	})
	cleanupRecoverableTransport(t, rt)
	bootRecoverable(t, rt)

	policy := NewIdleRestartPolicy(rt, "ping-rejecting", slog.Default())
	hd := NewHeartbeatDispatcher(rt, "ping-rejecting", policy, HeartbeatConfig{
		Interval:  30 * time.Millisecond,
		Timeout:   500 * time.Millisecond,
		MaxMisses: 3,
	})
	t.Cleanup(hd.Stop)
	hd.Start()

	// Wait until well over MaxMisses pings have actually been exchanged — in
	// production the counter was exhausted after MaxMisses pings (~30s).
	// LatencySamples grows once per attempted ping.
	waitForLifecycleCondition(t, 10*time.Second, func() bool {
		return len(hd.LatencySamples()) >= 6
	})

	rt.mu.Lock()
	failed := rt.failed
	restarts := rt.restartCount
	rt.mu.Unlock()
	if failed {
		t.Fatal("healthy plugin latched failed because plugin.ping got an error response")
	}
	if restarts != 0 {
		t.Fatalf("restartCount = %d, want 0 (error response to ping is evidence of life, not a crash)", restarts)
	}

	// The "first tool call" must work.
	resp, err := rt.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "meta",
		Method:    "status",
		RequestID: "first-tool-call",
	})
	if err != nil {
		t.Fatalf("first tool call failed: %v", err)
	}
	var result map[string]bool
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if !result["ok"] {
		t.Fatal("result[ok] = false, want true")
	}
}

// countingHook records every OnPluginUnhealthy invocation.
type countingHook struct {
	mu    sync.Mutex
	calls int
}

func (h *countingHook) OnPluginUnhealthy(string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.calls++
}

func (h *countingHook) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.calls
}

// timeoutSender always fails with a context deadline error — a real miss.
type timeoutSender struct{}

func (timeoutSender) Send(ctx context.Context, _ *Request) (*Response, error) {
	return nil, context.DeadlineExceeded
}

// TestLifecycle_HeartbeatMissesResetAfterUnhealthyHook drives doPing
// deterministically: after the hook fires at MaxMisses, the consecutive-miss
// counter must reset so the next unhealthy event again requires MaxMisses
// fresh misses. Without the reset, every single miss after the first
// escalation re-fires the hook (the production 10s restart cadence).
func TestLifecycle_HeartbeatMissesResetAfterUnhealthyHook(t *testing.T) {
	hook := &countingHook{}
	hd := NewHeartbeatDispatcher(timeoutSender{}, "wedged", hook, HeartbeatConfig{
		Interval:  time.Hour, // ticker never fires; we drive doPing directly
		Timeout:   10 * time.Millisecond,
		MaxMisses: 3,
	})

	for i := 0; i < 3; i++ {
		hd.doPing()
	}
	if got := hook.count(); got != 1 {
		t.Fatalf("hook calls after %d misses = %d, want 1", 3, got)
	}

	// Two more misses are below the threshold again — the hook must NOT fire.
	hd.doPing()
	hd.doPing()
	if got := hook.count(); got != 1 {
		t.Fatalf("hook calls after 2 post-escalation misses = %d, want 1 (misses must reset after the hook fires)", got)
	}

	// The third post-escalation miss completes a fresh MaxMisses window.
	hd.doPing()
	if got := hook.count(); got != 2 {
		t.Fatalf("hook calls after a full fresh miss window = %d, want 2", got)
	}
}

// errorRespondingSender mimics a plugin that answers pings with a protocol
// error response: evidence of life, not a crash.
type errorRespondingSender struct {
	sends atomic.Int32
}

func (s *errorRespondingSender) Send(context.Context, *Request) (*Response, error) {
	s.sends.Add(1)
	return nil, &ProtocolError{Code: "COMPONENT_NOT_AVAILABLE", Message: `component "plugin" is not available`}
}

// TestLifecycle_HeartbeatErrorResponseResetsMisses: an error response after
// real misses proves the plugin alive and must clear the miss streak.
func TestLifecycle_HeartbeatErrorResponseResetsMisses(t *testing.T) {
	hook := &countingHook{}
	hd := NewHeartbeatDispatcher(timeoutSender{}, "flappy", hook, HeartbeatConfig{
		Interval:  time.Hour,
		Timeout:   10 * time.Millisecond,
		MaxMisses: 3,
	})

	hd.doPing()
	hd.doPing()
	if got := heartbeatMisses(hd); got != 2 {
		t.Fatalf("misses = %d, want 2", got)
	}

	// Swap in an alive-but-ping-less sender: misses must reset, hook must not fire.
	hd.sender = &errorRespondingSender{}
	hd.doPing()
	if got := heartbeatMisses(hd); got != 0 {
		t.Fatalf("misses after error response = %d, want 0 (error response is evidence of life)", got)
	}
	if got := hook.count(); got != 0 {
		t.Fatalf("hook calls = %d, want 0", got)
	}
}

// activeSender reports in-flight requests and records ping attempts.
type activeSender struct {
	active int32
	sends  atomic.Int32
}

func (s *activeSender) Send(context.Context, *Request) (*Response, error) {
	s.sends.Add(1)
	return &Response{Type: TypeResponse}, nil
}

func (s *activeSender) ActiveRequests() int32 { return s.active }

// TestLifecycle_HeartbeatSkipsPingWhileRequestsInFlight: stdio plugins serve
// the protocol loop serially, so a ping during a long-running command cannot
// be answered until the command completes. A ping timeout in that state is
// not evidence of death; the dispatcher must not probe (and so cannot
// mis-count) while requests are in flight.
func TestLifecycle_HeartbeatSkipsPingWhileRequestsInFlight(t *testing.T) {
	sender := &activeSender{active: 1}
	hook := &countingHook{}
	hd := NewHeartbeatDispatcher(sender, "busy", hook, HeartbeatConfig{
		Interval:  time.Hour,
		Timeout:   10 * time.Millisecond,
		MaxMisses: 1,
	})

	hd.doPing()
	if got := sender.sends.Load(); got != 0 {
		t.Fatalf("ping sends while active = %d, want 0", got)
	}
	if got := hook.count(); got != 0 {
		t.Fatalf("hook calls = %d, want 0", got)
	}

	// Once idle, pings resume.
	sender.active = 0
	hd.doPing()
	if got := sender.sends.Load(); got != 1 {
		t.Fatalf("ping sends while idle = %d, want 1", got)
	}
}

// TestLifecycle_RestartIdleRehandshakesAndResetsCounter: an idle restart must
// re-run the init handshake on the fresh child (a protocol-correct plugin
// refuses to serve without it) and a successful handshake must reset the
// restart budget.
func TestLifecycle_RestartIdleRehandshakesAndResetsCounter(t *testing.T) {
	binary := buildLifecyclePlugin(t, strictInitPlugin)
	rt := NewRecoverableTransport(binary, RecoveryConfig{
		RequestTimeout: 5 * time.Second,
		MaxRestarts:    3,
	})
	cleanupRecoverableTransport(t, rt)
	bootRecoverable(t, rt)

	first := rt.CurrentTransport()

	if err := rt.restartIdle(); err != nil {
		t.Fatalf("restartIdle: %v", err)
	}

	restarted := rt.CurrentTransport()
	if restarted == nil || restarted == first {
		t.Fatal("expected a fresh transport after idle restart")
	}

	rt.mu.Lock()
	restarts := rt.restartCount
	failed := rt.failed
	rt.mu.Unlock()
	if failed {
		t.Fatal("transport marked failed after successful idle restart")
	}
	if restarts != 0 {
		t.Fatalf("restartCount = %d, want 0 (successful handshake+ready must reset the budget)", restarts)
	}

	// The restarted strict plugin only serves if it received init.
	resp, err := rt.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "meta",
		Method:    "status",
		RequestID: "post-restart",
	})
	if err != nil {
		t.Fatalf("send after idle restart failed (restart skipped the init handshake?): %v", err)
	}
	var result map[string]bool
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if !result["ok"] {
		t.Fatal("result[ok] = false, want true")
	}
}

// TestLifecycle_MaxRestartsLatchReapsChild: when the restart budget is
// exhausted and the plugin is declared dead, the still-running child process
// must be reaped, not leaked (production leaked pid 35758 until host exit).
func TestLifecycle_MaxRestartsLatchReapsChild(t *testing.T) {
	binary := buildLifecyclePlugin(t, strictInitPlugin)
	rt := NewRecoverableTransport(binary, RecoveryConfig{
		RequestTimeout: 5 * time.Second,
		MaxRestarts:    3,
	})
	cleanupRecoverableTransport(t, rt)
	bootRecoverable(t, rt)

	child := rt.CurrentTransport()
	if child == nil || child.cmd == nil || child.cmd.Process == nil {
		t.Fatal("no child process after boot")
	}
	proc := child.cmd.Process

	// Exhaust the restart budget, then trigger one more unhealthy event.
	rt.mu.Lock()
	rt.restartCount = rt.config.MaxRestarts
	rt.mu.Unlock()
	if err := rt.restartIdle(); err == nil {
		t.Fatal("expected max-restarts error")
	}

	rt.mu.Lock()
	failed := rt.failed
	current := rt.transport
	rt.mu.Unlock()
	if !failed {
		t.Fatal("transport not latched failed after exhausting restarts")
	}
	if current != nil {
		t.Fatal("declared-dead plugin still has a live transport reference")
	}

	waitForLifecycleCondition(t, 8*time.Second, func() bool {
		return !processAlive(proc)
	})
}

// TestLifecycle_FailedLatchRecoversAfterCooldown: a latched-failed plugin must
// be re-attempted on the next call after the cooldown instead of failing
// forever (production had no recovery path short of a host restart).
func TestLifecycle_FailedLatchRecoversAfterCooldown(t *testing.T) {
	binary := buildLifecyclePlugin(t, strictInitPlugin)
	rt := NewRecoverableTransport(binary, RecoveryConfig{
		RequestTimeout: 5 * time.Second,
		MaxRestarts:    3,
		FailedCooldown: 100 * time.Millisecond,
	})
	cleanupRecoverableTransport(t, rt)
	bootRecoverable(t, rt)

	// Latch the plugin failed (the active-command unhealthy path).
	rt.markFailed()

	if _, err := rt.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "meta",
		Method:    "status",
		RequestID: "while-latched",
	}); err == nil {
		t.Fatal("expected PLUGIN_CRASHED while latched within cooldown")
	} else if pe, ok := err.(*ProtocolError); !ok || pe.Code != "PLUGIN_CRASHED" {
		t.Fatalf("error = %v, want ProtocolError PLUGIN_CRASHED", err)
	}

	time.Sleep(150 * time.Millisecond)

	resp, err := rt.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "meta",
		Method:    "status",
		RequestID: "after-cooldown",
	})
	if err != nil {
		t.Fatalf("send after cooldown failed (no recovery path): %v", err)
	}
	var result map[string]bool
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	if !result["ok"] {
		t.Fatal("result[ok] = false, want true")
	}

	rt.mu.Lock()
	failed := rt.failed
	rt.mu.Unlock()
	if failed {
		t.Fatal("transport still latched failed after successful cooldown recovery")
	}
}
