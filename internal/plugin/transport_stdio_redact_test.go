package plugin

import (
	"bufio"
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestStdioTransport_RedactsSecretEnvValuesFromStderrCaptureAndLogs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stderr leak shell helper is POSIX-only")
	}

	const (
		workerSecret = "redact-stderr-worker-secret-token"
		apiSecret    = "redact-stderr-api-secret-token"
	)
	t.Setenv("WEFT_WORKER_CREDENTIAL", workerSecret)
	t.Setenv("WEFT_API_TOKEN", apiSecret)

	var logBuf bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	script := writeStderrLeakScript(t, workerSecret, apiSecret)
	transport := NewStdioTransportWithMode(script, "stderr-redact", EnvModeObserve)
	t.Cleanup(func() {
		if transport.cmd != nil && transport.cmd.Process != nil {
			_ = transport.cmd.Process.Kill()
		}
		_ = transport.Close()
	})

	if err := transport.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// close(stderrDone) after stderr EOF is a happens-before edge, not a timing
	// guess: the helper script exits, so the edge always arrives after every
	// captured line has been appended. A local timeout is deliberately absent;
	// if the plugin ever fails to exit, the go test package timeout will produce
	// a stack dump naming this blocked wait instead of an unhelpful "condition not
	// met before timeout" from a fixed ceiling. Five consecutive runs on one
	// machine ranged from 133ms to 4.29s here (about a 32x spread against the old
	// 5s ceiling), which is why a fixed duration was the wrong instrument.
	transport.mu.Lock()
	stderrDrained := transport.stderrDone
	transport.mu.Unlock()
	<-stderrDrained

	stderr := string(transport.Stderr())
	if strings.Contains(stderr, workerSecret) {
		t.Fatalf("stderr capture contains raw worker secret: %q", stderr)
	}
	if strings.Contains(stderr, apiSecret) {
		t.Fatalf("stderr capture contains raw API secret: %q", stderr)
	}
	if !strings.Contains(stderr, "[REDACTED]") {
		t.Fatalf("stderr capture missing redaction marker: %q", stderr)
	}

	logs := logBuf.String()
	if strings.Contains(logs, workerSecret) {
		t.Fatalf("slog output contains raw worker secret: %q", logs)
	}
	if strings.Contains(logs, apiSecret) {
		t.Fatalf("slog output contains raw API secret: %q", logs)
	}
	if !strings.Contains(logs, "[REDACTED]") {
		t.Fatalf("slog output missing redaction marker: %q", logs)
	}
}

func TestStdioTransport_RedactsSetEnvInjectedSecretFromStderrCaptureAndLogs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stderr leak shell helper is POSIX-only")
	}

	const workerSecret = "redact-stderr-setenv-worker-secret-token"
	t.Setenv("WEFT_WORKER_CREDENTIAL", "")

	var logBuf bytes.Buffer
	previousLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previousLogger) })

	script := writeStderrLeakScript(t, workerSecret)
	transport := NewStdioTransportWithMode(script, "stderr-redact-setenv", EnvModeObserve)
	transport.SetEnv("WEFT_WORKER_CREDENTIAL", workerSecret)
	t.Cleanup(func() {
		if transport.cmd != nil && transport.cmd.Process != nil {
			_ = transport.cmd.Process.Kill()
		}
		_ = transport.Close()
	})

	if err := transport.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}

	// Waiting for stderr EOF via close(stderrDone) gives this assertion a real
	// happens-before relationship rather than a scheduling estimate. This helper
	// always exits after writing its leak, so the drain-complete edge must arrive.
	// There is intentionally no per-wait timeout: a process that stops exiting is
	// better diagnosed by go test's package-timeout stack dump pointing at this
	// exact receive than by "condition not met before timeout" from an arbitrary
	// bound. The healthy wait at THIS site varied from 140ms to 3.90s over five
	// consecutive runs on one machine (~28x spread), demonstrating why elapsed
	// time is the wrong synchronization mechanism here.
	transport.mu.Lock()
	stderrDrained := transport.stderrDone
	transport.mu.Unlock()
	<-stderrDrained

	assertRedactedDiagnostic(t, "stderr capture", string(transport.Stderr()), workerSecret)
	assertRedactedDiagnostic(t, "slog output", logBuf.String(), workerSecret)
}

func TestStdioTransport_RedactsSecretEnvValuesFromProgressFallback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("progress fallback shell helper is POSIX-only")
	}

	const apiSecret = "redact-progress-api-secret-token"
	t.Setenv("WEFT_API_TOKEN", apiSecret)

	originalStderr := os.Stderr
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe stderr: %v", err)
	}
	os.Stderr = writer
	restoreStderr := sync.OnceFunc(func() {
		os.Stderr = originalStderr
		_ = writer.Close()
	})
	t.Cleanup(func() {
		restoreStderr()
		_ = reader.Close()
	})

	var lines []string
	drained := make(chan struct{})
	go func() {
		defer close(drained)
		scanner := bufio.NewScanner(reader)
		for scanner.Scan() {
			lines = append(lines, scanner.Text())
		}
	}()

	script := writeProgressMessageScript(t, apiSecret)
	transport := NewStdioTransportWithMode(script, "progress-redact", EnvModeObserve)
	t.Cleanup(func() {
		if transport.cmd != nil && transport.cmd.Process != nil {
			_ = transport.cmd.Process.Kill()
		}
		_ = transport.Close()
	})

	if err := transport.Start(); err != nil {
		t.Fatalf("Start: %v", err)
	}
	transport.StartReadLoop()

	transport.mu.Lock()
	readLoopDone := transport.stdoutDone
	transport.mu.Unlock()

	// readLoop's close(stdoutDone) happens after stdout EOF, so receiving here
	// establishes a happens-before edge for processing every emitted frame; it is
	// a synchronization point, not a timing guess.
	// Deliberately use no local timeout: if the subprocess truly hangs, go test's
	// package timeout provides a stack dump identifying this exact blocked wait,
	// which is more informative than blaming redaction after an arbitrary deadline.
	<-readLoopDone

	restoreStderr()
	<-drained

	var fallbackLine string
	for _, line := range lines {
		if strings.Contains(line, apiSecret) {
			t.Fatalf("captured stderr contains raw secret %q in line %q", apiSecret, line)
		}
		if fallbackLine == "" && strings.HasPrefix(line, "[plugin] ") {
			fallbackLine = line
		}
	}
	if fallbackLine == "" {
		t.Fatalf("read loop finished without writing a progress fallback line; captured stderr: %q", lines)
	}
	assertRedactedDiagnostic(t, "progress fallback", fallbackLine, apiSecret)
}

func assertRedactedDiagnostic(t *testing.T, name, text string, secrets ...string) {
	t.Helper()
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Fatalf("%s contains raw secret %q: %q", name, secret, text)
		}
	}
	if !strings.Contains(text, secretRedactionMarker) {
		t.Fatalf("%s missing redaction marker: %q", name, text)
	}
}

func writeStderrLeakScript(t *testing.T, secrets ...string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "stderr-leak.sh")
	body := "#!/bin/sh\n"
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		body += "echo \"leaking: " + secret + "\" 1>&2\n"
	}
	body += "exit 1\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write stderr leak script: %v", err)
	}
	return script
}

func writeProgressMessageScript(t *testing.T, secret string) string {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "progress-message.sh")
	body := "#!/bin/sh\n" +
		"printf '%s\\n' '{\"type\":\"progress\",\"message\":\"progress: " + secret + "\"}'\n" +
		"exit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatalf("write progress message script: %v", err)
	}
	return script
}
