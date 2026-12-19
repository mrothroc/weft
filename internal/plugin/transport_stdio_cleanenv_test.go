package plugin

import (
	"bufio"
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// writeEnvDumpScript writes a POSIX shell script that dumps its environment to
// the given output file, then exits. It is used as a stand-in plugin binary so
// the test can inspect exactly which env vars the child process received.
func writeEnvDumpScript(t *testing.T, outPath string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("env-dump shell helper is POSIX-only")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "env-dump.sh")
	// `env` prints KEY=VALUE lines for the child's environment.
	body := "#!/bin/sh\nenv > " + outPath + "\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write env-dump script: %v", err)
	}
	return script
}

// readChildEnvKeys spawns the transport, waits for the child to exit, and
// returns the set of env KEY names the child observed.
func readChildEnvKeys(t *testing.T, transport *StdioTransport, outPath string) map[string]string {
	t.Helper()
	if err := transport.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	// The child writes the env file then exits; wait for it.
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(outPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child did not write env dump within deadline")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = transport.Close()

	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read env dump: %v", err)
	}
	out := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)
	for scanner.Scan() {
		line := scanner.Text()
		if i := strings.IndexByte(line, '='); i > 0 {
			out[line[:i]] = line[i+1:]
		}
	}
	return out
}

// TestStdioTransport_EnforceModeDropsNonAllowlistedEnv is the core security
// acceptance proof: under enforce mode a non-allowlisted, non-injected ambient
// var does NOT reach the child, while PATH/HOME and an injected key DO.
func TestStdioTransport_EnforceModeDropsNonAllowlistedEnv(t *testing.T) {
	t.Setenv("WEFT_LEAK_PROBE", "secret")
	t.Setenv("PATH", os.Getenv("PATH")) // ensure PATH present for the test process

	outPath := filepath.Join(t.TempDir(), "env.out")
	script := writeEnvDumpScript(t, outPath)

	transport := NewStdioTransportWithMode(script, "env-dump", EnvModeEnforce)
	// Inject a host key the way the wiring layer does.
	transport.SetEnv("WEFT_DB", "/tmp/weft.db")

	env := readChildEnvKeys(t, transport, outPath)

	if _, leaked := env["WEFT_LEAK_PROBE"]; leaked {
		t.Fatalf("non-allowlisted WEFT_LEAK_PROBE leaked to child in enforce mode")
	}
	if _, ok := env["PATH"]; !ok {
		t.Fatalf("PATH must reach the child (plugin would not boot)")
	}
	if _, ok := env["HOME"]; !ok {
		// HOME may be unset in some CI; only assert if the host had it.
		if os.Getenv("HOME") != "" {
			t.Fatalf("HOME must reach the child when set on host")
		}
	}
	if env["WEFT_DB"] != "/tmp/weft.db" {
		t.Fatalf("injected WEFT_DB = %q, want /tmp/weft.db", env["WEFT_DB"])
	}
}

// TestStdioTransport_EnforceModeDropsEnvWithNoInjectedKeys closes the
// zero-injected-key gap: a transport on which SetEnv/UnsetEnv is never called
// must still build the clean base in Start(), not fall back to full inherit.
func TestStdioTransport_EnforceModeDropsEnvWithNoInjectedKeys(t *testing.T) {
	t.Setenv("WEFT_LEAK_PROBE", "secret")

	outPath := filepath.Join(t.TempDir(), "env.out")
	script := writeEnvDumpScript(t, outPath)

	transport := NewStdioTransportWithMode(script, "env-dump", EnvModeEnforce)
	// Deliberately NO SetEnv/UnsetEnv calls.

	env := readChildEnvKeys(t, transport, outPath)

	if _, leaked := env["WEFT_LEAK_PROBE"]; leaked {
		t.Fatalf("WEFT_LEAK_PROBE leaked: zero-injected-key transport fell back to full inherit")
	}
	if _, ok := env["PATH"]; !ok {
		t.Fatalf("PATH must still reach the child")
	}
}

// TestStdioTransport_DefaultModeFailsClosed proves the production constructor's
// resolved default rejects non-allowlisted ambient env.
func TestStdioTransport_DefaultModeFailsClosed(t *testing.T) {
	t.Setenv(envModeVar, "")
	t.Setenv("WEFT_LEAK_PROBE", "secret")
	t.Setenv("PATH", os.Getenv("PATH")) // ensure PATH present for the test process

	outPath := filepath.Join(t.TempDir(), "env.out")
	script := writeEnvDumpScript(t, outPath)

	transport := NewStdioTransportNamed(script, "env-dump")
	env := readChildEnvKeys(t, transport, outPath)

	if _, leaked := env["WEFT_LEAK_PROBE"]; leaked {
		t.Fatalf("non-allowlisted WEFT_LEAK_PROBE leaked to child in default mode")
	}
	if _, ok := env["PATH"]; !ok {
		t.Fatalf("PATH must reach the child")
	}
}

// TestStdioTransport_ObserveModeInheritsButAudits proves observe mode is
// behaviour-neutral (child still sees the probe) AND emits an audit record
// naming the would-drop key.
func TestStdioTransport_ObserveModeInheritsButAudits(t *testing.T) {
	t.Setenv("WEFT_LEAK_PROBE", "secret")

	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	defer slog.SetDefault(prev)

	outPath := filepath.Join(t.TempDir(), "env.out")
	script := writeEnvDumpScript(t, outPath)

	transport := NewStdioTransportWithMode(script, "env-dump", EnvModeObserve)
	env := readChildEnvKeys(t, transport, outPath)

	if _, ok := env["WEFT_LEAK_PROBE"]; !ok {
		t.Fatalf("observe mode must NOT drop env: WEFT_LEAK_PROBE missing from child")
	}
	log := buf.String()
	if !strings.Contains(log, "plugin env audit") || !strings.Contains(log, "would_drop") {
		t.Fatalf("observe mode must emit a would_drop audit record, got: %s", log)
	}
	if !strings.Contains(log, "WEFT_LEAK_PROBE") {
		t.Fatalf("audit record must name the would-drop key, got: %s", log)
	}
}

// TestStdioTransport_CredentialBlockedInBothModes proves the credential
// boundary is preserved regardless of mode: a credential key explicitly blocked
// via UnsetEnv never reaches the child even in observe mode (BlockedEnv
// backstop), and is doubly excluded in enforce mode.
func TestStdioTransport_CredentialBlockedInBothModes(t *testing.T) {
	for _, mode := range []PluginEnvMode{EnvModeObserve, EnvModeEnforce} {
		t.Run(mode.String(), func(t *testing.T) {
			t.Setenv("WEFT_API_TOKEN", "operator-token")

			outPath := filepath.Join(t.TempDir(), "env.out")
			script := writeEnvDumpScript(t, outPath)

			transport := NewStdioTransportWithMode(script, "env-dump", mode)
			// Wiring layer blocks credentials for plugins without
			// consumes_credentials.
			transport.UnsetEnv("WEFT_API_TOKEN")

			env := readChildEnvKeys(t, transport, outPath)
			if _, leaked := env["WEFT_API_TOKEN"]; leaked {
				t.Fatalf("WEFT_API_TOKEN leaked to child in %s mode", mode)
			}
		})
	}
}

// TestRecoverable_EnforceModeReplayedAcrossRestart proves the env mode is
// threaded through RecoverableTransport so a re-spawned (restarted) child also
// gets the clean env, not a full inherit.
func TestRecoverable_EnforceModeReplayedAcrossRestart(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("env-dump shell helper is POSIX-only")
	}
	t.Setenv(envModeVar, "enforce")
	t.Setenv("WEFT_LEAK_PROBE", "secret")

	outPath := filepath.Join(t.TempDir(), "env.out")
	script := writeEnvDumpScript(t, outPath)

	rt := NewRecoverableTransport(script, DefaultRecoveryConfig())
	if rt.envMode != EnvModeEnforce {
		t.Fatalf("RecoverableTransport envMode = %v, want enforce (resolved from WEFT_PLUGIN_ENV_MODE)", rt.envMode)
	}
	rt.SetEnv("WEFT_DB", "/tmp/weft.db")

	// First spawn (acts as the "restarted" subprocess construction path).
	if err := rt.start(); err != nil {
		t.Fatalf("start: %v", err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		if _, err := os.Stat(outPath); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("child did not write env dump")
		}
		time.Sleep(10 * time.Millisecond)
	}
	_ = rt.Close()

	data, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read env dump: %v", err)
	}
	dump := string(data)
	if strings.Contains(dump, "WEFT_LEAK_PROBE=") {
		t.Fatalf("restarted child inherited non-allowlisted WEFT_LEAK_PROBE; replay not applied")
	}
	if !strings.Contains(dump, "WEFT_DB=/tmp/weft.db") {
		t.Fatalf("restarted child missing injected WEFT_DB")
	}
	if !strings.Contains(dump, "PATH=") {
		t.Fatalf("restarted child missing PATH")
	}
}

// TestStdioTransport_EnforceModePassesHeadlessKeychainSwitch proves the
// headless no-keychain switch reaches a plugin child under the default enforce
// mode. Without it a plugin that keeps its session in the OS keychain cannot be
// told to use its file store on a host with no keychain session (an SSH login
// to a macOS machine, a CI container), and its keychain calls fail or block.
func TestStdioTransport_EnforceModePassesHeadlessKeychainSwitch(t *testing.T) {
	t.Setenv("WEFT_NO_KEYCHAIN", "1")

	outPath := filepath.Join(t.TempDir(), "env.out")
	script := writeEnvDumpScript(t, outPath)

	env := readChildEnvKeys(t, NewStdioTransportWithMode(script, "env-dump", EnvModeEnforce), outPath)

	if env["WEFT_NO_KEYCHAIN"] != "1" {
		t.Fatalf("WEFT_NO_KEYCHAIN = %q in the enforce-mode child, want 1", env["WEFT_NO_KEYCHAIN"])
	}
}

// TestStdioTransport_EnforceModePassesReviewMaxBytes proves the documented
// review-size override reaches a plugin child under the default enforce mode.
// weft-local's reviewbudget resolves its cap from this key in the plugin's own
// process environment, so an allowlist omission silently ignores an operator's
// override for large repositories.
func TestStdioTransport_EnforceModePassesReviewMaxBytes(t *testing.T) {
	t.Setenv("WEFT_REVIEW_MAX_BYTES", "1048576")

	outPath := filepath.Join(t.TempDir(), "env.out")
	script := writeEnvDumpScript(t, outPath)

	env := readChildEnvKeys(t, NewStdioTransportWithMode(script, "env-dump", EnvModeEnforce), outPath)

	if env["WEFT_REVIEW_MAX_BYTES"] != "1048576" {
		t.Fatalf("WEFT_REVIEW_MAX_BYTES = %q in the enforce-mode child, want 1048576", env["WEFT_REVIEW_MAX_BYTES"])
	}
}

func TestStdioTransport_AmbientLoginNameByMode(t *testing.T) {
	t.Setenv("USER", "first")
	t.Setenv("LOGNAME", "second")
	for _, mode := range []PluginEnvMode{EnvModeEnforce, EnvModeObserve} {
		out := filepath.Join(t.TempDir(), "env")
		child := NewStdioTransportWithMode(writeEnvDumpScript(t, out), "probe", mode)
		env := readChildEnvKeys(t, child, out)
		for k, want := range map[string]string{"USER": "first", "LOGNAME": "second"} {
			if got, ok := env[k]; ok != (mode == EnvModeObserve) || (ok && got != want) {
				t.Errorf("%s %s=%q present=%v", mode, k, got, ok)
			}
		}
	}
}
