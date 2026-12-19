package plugin

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecoverable_Timeout(t *testing.T) {
	// Use a script instead of compiled binary — easier to kill.
	dir := t.TempDir()
	script := filepath.Join(dir, "slow-plugin")
	content := `#!/bin/sh
# Read stdin but never write a response
cat > /dev/null
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	config := RecoveryConfig{
		RequestTimeout: 200 * time.Millisecond,
		MaxRestarts:    0, // no restarts for timeout test
		BaseDelay:      10 * time.Millisecond,
	}

	rt := NewRecoverableTransport(script, config)
	t.Cleanup(func() {
		rt.Close()
		// Kill any leftover process.
		if rt.transport != nil && rt.transport.cmd != nil && rt.transport.cmd.Process != nil {
			rt.transport.cmd.Process.Kill()
		}
	})

	_, err := rt.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		RequestID: "r1",
	})

	if err == nil {
		t.Fatal("expected timeout error")
	}
	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "TIMEOUT" {
		t.Errorf("code = %q, want %q", pe.Code, "TIMEOUT")
	}
}

// TestRecoverable_DefaultRequestTimeoutBudget pins the host-side outer envelope
// of the R6 worker stdio hop chain (host -> stdio -> cloud plugin -> HTTP -> C2).
//
// The R6 budget invariant (docs/architecture/daemon-stdio-protocol.md "Timeout
// budget") is that the layers nest INNER < OUTER: the cloud plugin's C2 HTTP
// client timeout (30s) must sit well
// inside this host stdio recovery envelope so a slow C2 surfaces as an HTTP error
// within the live stdio request rather than hanging the transport. This test
// guards the host half of that contract: the default outer envelope is 10 minutes
// and is comfortably larger than the 30s inner C2 call (and the largest cloud HTTP
// client timeout, also 30s). A change here is a deliberate protocol-budget
// decision, not a casual edit.
func TestRecoverable_DefaultRequestTimeoutBudget(t *testing.T) {
	const innerC2HTTPTimeout = 30 * time.Second // the cloud plugin's inner C2 HTTP client timeout

	got := DefaultRecoveryConfig().RequestTimeout
	if got != 10*time.Minute {
		t.Fatalf("DefaultRecoveryConfig().RequestTimeout = %v, want 10m (R6 outer stdio envelope; see daemon-stdio-protocol.md)", got)
	}
	if got <= innerC2HTTPTimeout {
		t.Fatalf("outer stdio envelope (%v) must exceed inner C2 HTTP timeout (%v) so a stuck C2 call fails as an HTTP error inside the live stdio request, not a hung transport", got, innerC2HTTPTimeout)
	}
	// Sanity: a generous safety margin (at least 4x) keeps the nesting clearly
	// inner<outer even if the inner C2 timeout is later raised somewhat.
	if got < 4*innerC2HTTPTimeout {
		t.Errorf("outer stdio envelope (%v) is less than 4x the inner C2 HTTP timeout (%v); re-check the R6 hop-chain budget", got, innerC2HTTPTimeout)
	}
}

func TestRecoverable_CrashedPluginRetries(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "crash-plugin")
	content := `#!/bin/sh
# Consume one request line, then die before sending a response.
read _ || exit 1
exit 1
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	config := RecoveryConfig{
		RequestTimeout: 10 * time.Second,
		MaxRestarts:    3,
		BaseDelay:      10 * time.Millisecond,
	}

	rt := NewRecoverableTransport(script, config)
	defer rt.Close()

	_, err := rt.Send(context.Background(), &Request{
		Type:      TypeRequest,
		Component: "gates",
		Method:    "evaluate",
		RequestID: "r1",
	})

	if err == nil {
		t.Fatal("expected error after max restarts")
	}
	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "PLUGIN_CRASHED" && pe.Code != "TIMEOUT" {
		t.Errorf("code = %q, want %q or %q", pe.Code, "PLUGIN_CRASHED", "TIMEOUT")
	}
}

func TestRecoverable_FailedPluginRejectsRequests(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "crash-plugin")
	content := `#!/bin/sh
exit 1
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	config := RecoveryConfig{
		RequestTimeout: 10 * time.Second,
		MaxRestarts:    1,
		BaseDelay:      10 * time.Millisecond,
	}

	rt := NewRecoverableTransport(script, config)
	defer rt.Close()

	// First call exhausts restarts.
	_, _ = rt.Send(context.Background(), &Request{RequestID: "r1"})

	// Second call should fail immediately.
	_, err := rt.Send(context.Background(), &Request{RequestID: "r2"})
	if err == nil {
		t.Fatal("expected error for failed plugin")
	}
	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T", err)
	}
	if pe.Code != "PLUGIN_CRASHED" {
		t.Errorf("code = %q, want %q", pe.Code, "PLUGIN_CRASHED")
	}
}

func TestRecoverable_ActiveCrashDoesNotBackoff(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "crash-plugin")
	content := `#!/bin/sh
exit 1
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	config := RecoveryConfig{
		RequestTimeout: 10 * time.Second,
		MaxRestarts:    3,
		BaseDelay:      50 * time.Millisecond,
	}

	rt := NewRecoverableTransport(script, config)
	defer rt.Close()

	_, err := rt.Send(context.Background(), &Request{RequestID: "r1"})
	if err == nil {
		t.Fatal("expected active crash error")
	}

	pe, ok := err.(*ProtocolError)
	if !ok {
		t.Fatalf("expected ProtocolError, got %T: %v", err, err)
	}
	if pe.Code != "PLUGIN_CRASHED" {
		t.Errorf("code = %q, want %q", pe.Code, "PLUGIN_CRASHED")
	}
	if rt.restartCount != 0 {
		t.Errorf("restartCount = %d, want 0", rt.restartCount)
	}
}

func TestRecoverable_RestartIdleHonorsMaxRestarts(t *testing.T) {
	binPath, lookErr := exec.LookPath("true")
	if lookErr != nil {
		t.Skipf("'true' not on PATH: %v", lookErr)
	}

	rt := NewRecoverableTransport(binPath, RecoveryConfig{
		RequestTimeout: time.Second,
		MaxRestarts:    2,
		BaseDelay:      10 * time.Millisecond,
		FailedCooldown: time.Hour,
	})
	t.Cleanup(func() { _ = rt.Close() })

	if err := rt.restartIdle(); err == nil {
		t.Fatal("expected first idle restart handshake failure")
	}
	if rt.restartCount != 1 {
		t.Fatalf("restartCount = %d, want 1", rt.restartCount)
	}
	if rt.failed {
		t.Fatal("transport marked failed before restart budget was exhausted")
	}

	if err := rt.restartIdle(); err == nil {
		t.Fatal("expected second idle restart handshake failure")
	}
	if !rt.failed {
		t.Fatal("transport not marked failed after exhausting restart budget")
	}
	if rt.transport != nil {
		t.Fatal("transport reference retained after failure latch")
	}

	err := rt.restartIdle()
	if err == nil {
		t.Fatal("expected permanent failure error")
	}
	if !strings.Contains(err.Error(), "permanently failed") {
		t.Fatalf("error = %v, want permanently failed", err)
	}
}

// TestRecoverable_UnsetEnv_PropagatesToRestarts proves that an env key
// blocked via UnsetEnv stays blocked after a process restart. This is the
// load-bearing path for credential scoping: the recoverable transport is
// what plugin manager.go actually uses, and a crash-restart must not
// silently re-leak operator tokens.
func TestRecoverable_UnsetEnv_PropagatesToRestarts(t *testing.T) {
	t.Setenv("WEFT_API_TOKEN", "operator-secret")

	binPath, lookErr := exec.LookPath("true")
	if lookErr != nil {
		t.Skipf("'true' not on PATH: %v", lookErr)
	}
	rt := NewRecoverableTransport(binPath, DefaultRecoveryConfig())
	rt.UnsetEnv("WEFT_API_TOKEN")
	t.Cleanup(func() { _ = rt.Close() })

	// First start.
	if err := rt.start(); err != nil {
		t.Fatalf("first start: %v", err)
	}
	for _, kv := range rt.transport.cmd.Env {
		if len(kv) >= len("WEFT_API_TOKEN=") && kv[:len("WEFT_API_TOKEN=")] == "WEFT_API_TOKEN=" {
			t.Fatalf("first start leaked WEFT_API_TOKEN: %s", kv)
		}
	}

	// Simulate a restart by re-invoking start().
	if err := rt.start(); err != nil {
		t.Fatalf("restart: %v", err)
	}
	for _, kv := range rt.transport.cmd.Env {
		if len(kv) >= len("WEFT_API_TOKEN=") && kv[:len("WEFT_API_TOKEN=")] == "WEFT_API_TOKEN=" {
			t.Fatalf("restart leaked WEFT_API_TOKEN: %s", kv)
		}
	}

	// Calling UnsetEnv twice with the same key must not duplicate state.
	rt.UnsetEnv("WEFT_API_TOKEN")
	if len(rt.blockedEnv) != 1 {
		t.Errorf("blockedEnv has duplicates: %v", rt.blockedEnv)
	}
}

// Capture just the two test inputs before acknowledging each handshake.
// An empty assignment prints an empty line, distinct from an absent key.
func loginProbe(t *testing.T) string {
	t.Helper()
	dir := writePluginYAML(t, "login-probe", "1.0.0", "run")
	const script = `#!/bin/sh
read line
printf '%s\n' "${USER-absent}" "${LOGNAME-absent}" > "$0.login"
printf '%s\n' '{"type":"init_response","name":"login-probe","version":"1.0.0","protocol_version":"1.0","components":["gates"]}'
cat >/dev/null
`
	if err := os.WriteFile(filepath.Join(dir, "run"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func observeLogin(t *testing.T, dir, user, login string) {
	t.Helper()
	path := filepath.Join(dir, "run.login")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if string(data) != user+"\n"+login+"\n" {
		t.Errorf("child login %q, want %s and %s", data, user, login)
	}
}

func TestRecoverable_LoginNameReplay(t *testing.T) {
	for _, mode := range []string{"enforce", "observe"} {
		for _, tc := range []struct {
			name                      string
			consume                   bool
			user, wantUser, wantLogin string
		}{
			{"both", true, "first", "first", "second"},
			{"only-login", true, "", "absent", "second"},
			{"off", false, "first", "absent", "absent"},
		} {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Setenv(envModeVar, mode)
				t.Setenv("USER", tc.user)
				t.Setenv("LOGNAME", "second")
				dir := loginProbe(t)
				rt := NewRecoverableTransport(filepath.Join(dir, "run"), DefaultRecoveryConfig())
				t.Cleanup(func() { _ = rt.Close() })
				BuildPluginEnvironment("", "", "", nil, nil, &Manifest{ConsumesLoginName: tc.consume}).ApplyToTransport(rt)
				if err := rt.restartIdle(); err != nil {
					t.Fatal(err)
				}
				first := rt.CurrentTransport()
				ambient := mode == "observe" && !tc.consume
				if ambient {
					observeLogin(t, dir, "first", "second")
				} else {
					observeLogin(t, dir, tc.wantUser, tc.wantLogin)
				}
				t.Setenv("USER", "changed")
				t.Setenv("LOGNAME", "changed")
				if err := rt.restartIdle(); err != nil {
					t.Fatal(err)
				}
				if rt.CurrentTransport() == first {
					t.Fatal("no replacement child")
				}
				if ambient {
					observeLogin(t, dir, "changed", "changed")
				} else {
					observeLogin(t, dir, tc.wantUser, tc.wantLogin)
				}
			})
		}
	}
}
