package plugin

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func diagnosticMode() string {
	for i, a := range os.Args {
		if a == "--" && i+1 < len(os.Args) {
			return os.Args[i+1]
		}
	}
	return ""
}

func TestInitDiagnosticChild(t *testing.T) {
	mode := diagnosticMode()
	if mode == "" {
		return
	}
	seq := 0
	starts := make(map[string]int64)
	emit := func(phase, event string, elapsed int64) {
		seq++
		if event == "begin" {
			starts[phase] = time.Now().Add(-5 * time.Millisecond).UnixNano()
		}
		b, err := json.Marshal(map[string]any{"version": 1, "sequence": seq, "phase": phase, "event": event, "started_unix_nano": starts[phase], "elapsed_ns": elapsed})
		if err != nil {
			panic(err)
		}
		fmt.Fprintln(os.Stderr, "WEFT_INIT_PROGRESS "+string(b))
	}
	if mode == "secret" {
		emit("phaseconfidentialtoken", "begin", 0)
	}
	if mode != "fallback" && mode != "secret" {
		emit("configuration", "begin", 0)
		emit("configuration", "end", 5000000)
		if mode == "crowded" {
			for i := 0; i < 32; i++ {
				phase := fmt.Sprintf("startup_phase_%02d", i)
				emit(phase, "begin", 0)
				emit(phase, "end", 5000000)
			}
		}
		if mode != "inactive" {
			emit("slow_init", "begin", 0)
		}
	}
	if mode == "eviction" {
		for i := 0; i < 80; i++ {
			fmt.Fprintln(os.Stderr, strings.Repeat("x", 1024))
		}
	}
	fmt.Fprintln(os.Stderr, "DIAGNOSTIC_READY")
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), `"type":"shutdown"`) {
			if mode == "snapshot" {
				emit("shutdown", "begin", 0)
				time.Sleep(100 * time.Millisecond)
			}
			return
		}
	}
}

func diagnosticTransport(t *testing.T, mode string) *StdioTransport {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tr := NewStdioTransportNamed(binary, "diagnostic-child", "-test.run=^TestInitDiagnosticChild$", "--", mode)
	if err := tr.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tr.Close() })
	deadline := time.Now().Add(15 * time.Second)
	for !strings.Contains(string(tr.Stderr()), "DIAGNOSTIC_READY") {
		if time.Now().After(deadline) {
			t.Fatal("diagnostic child readiness missing")
		}
		time.Sleep(time.Millisecond)
	}
	return tr
}

func TestHandshakeTimeoutReportsRunningInitPhase(t *testing.T) {
	tr := diagnosticTransport(t, "slow")
	var out bytes.Buffer
	_, err := ExchangeHandshake(tr, slog.New(slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelError})), 80*time.Millisecond)
	if !errors.Is(err, ErrHandshakeTimeout) {
		t.Fatalf("timeout sentinel lost: %v", err)
	}
	if !strings.Contains(out.String(), "init_phase=slow_init") {
		t.Fatalf("timeout diagnostic missing running phase: %s", out.String())
	}
	if !strings.Contains(err.Error(), "init_phase=slow_init") {
		t.Fatalf("timeout error missing running phase: %v", err)
	}
	for _, want := range []string{"level=ERROR", "configuration:5.000ms", "init_phase_elapsed_ms="} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("timeout diagnostic missing %s: %s", want, out.String())
		}
	}
	t.Log(out.String())
}

func TestHandshakeBoundaryHost(t *testing.T) {
	mode := diagnosticMode()
	if mode == "" {
		return
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	tr := diagnosticTransport(t, mode)
	_, err := ExchangeHandshake(tr, slog.Default(), 80*time.Millisecond)
	fmt.Fprintf(os.Stderr, "Error: %v\n", err)
	os.Exit(1)
}

func TestHandshakeTimeoutReachesCLIBoundaryFailureText(t *testing.T) {
	for _, mode := range []string{"slow", "crowded"} {
		t.Run(mode, func(t *testing.T) {
			binary, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "-test.run=^TestHandshakeBoundaryHost$", "--", mode)
			cmd.WaitDelay = time.Second
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr
			err = cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("host boundary exit: %v\n%s", err, stderr.String())
			}
			excerpt := stderr.String()
			if len(excerpt) > 512 {
				excerpt = excerpt[:512] + " [truncated]"
			}
			failure := fmt.Sprintf("CLI boundary [fixture]: exit=1 stdout=%s stderr=%s", stdout.String(), excerpt)
			if !strings.Contains(failure, "init_phase=slow_init") {
				t.Fatalf("CLI failure text missing init_phase: %s", failure)
			}
			if !strings.Contains(failure, "level=ERROR") {
				t.Fatalf("CLI failure text missing ERROR timeout diagnostic: %s", failure)
			}
			if !strings.Contains(stderr.String(), "Error: handshake_timeout:") || !strings.Contains(strings.Split(stderr.String(), "Error:")[1], "init_phase=slow_init") {
				t.Fatalf("CLI returned error missing init_phase: %s", stderr.String())
			}
			if !strings.Contains(stderr.String(), "configuration:5.000ms") {
				t.Fatalf("completed phase duration mismatch: %s", stderr.String())
			}
			if !strings.Contains(failure, "init_phase_elapsed_ms=") {
				t.Fatalf("CLI failure text missing active elapsed: %s", failure)
			}
			if mode == "slow" && (!strings.Contains(failure, "configuration:5.000ms") || !strings.Contains(failure, "slow_init:")) {
				t.Fatalf("CLI failure text missing fixture phase timings: %s", failure)
			}
			t.Logf("TIMEOUT STDERR:\n%sCLI FAILURE TEXT:\n%s", stderr.String(), failure)
		})
	}
}

func TestHandshakeTimeoutSnapshotPrecedesShutdown(t *testing.T) {
	tr := diagnosticTransport(t, "snapshot")
	var out bytes.Buffer
	_, err := ExchangeHandshake(tr, slog.New(slog.NewTextHandler(&out, nil)), 40*time.Millisecond)
	if !strings.Contains(out.String(), "init_phase=slow_init") || !strings.Contains(err.Error(), "init_phase=slow_init") {
		t.Fatalf("timeout snapshot changed during shutdown: %v %s", err, out.String())
	}
}
func TestHandshakeDiagnosticsSurviveStderrEviction(t *testing.T) {
	tr := diagnosticTransport(t, "eviction")
	var out bytes.Buffer
	_, err := ExchangeHandshake(tr, slog.New(slog.NewTextHandler(&out, nil)), 40*time.Millisecond)
	if !strings.Contains(out.String(), "init_phase=slow_init") {
		t.Fatalf("running phase lost after stderr tail eviction: %v %s", err, out.String())
	}
}
func TestHandshakeTimeoutWithoutMarkers(t *testing.T) {
	for _, tc := range []struct{ mode, phase string }{{"fallback", "process_bootstrap"}, {"inactive", "awaiting_init_response"}} {
		t.Run(tc.mode, func(t *testing.T) {
			tr := diagnosticTransport(t, tc.mode)
			var out bytes.Buffer
			_, err := ExchangeHandshake(tr, slog.New(slog.NewTextHandler(&out, nil)), 40*time.Millisecond)
			if !strings.Contains(err.Error(), "init_phase="+tc.phase) {
				t.Fatalf("fallback phase missing: %v %s", err, out.String())
			}
		})
	}
}
func TestExchangeHandshakeExplicitDeadlineHonored(t *testing.T) {
	tr := diagnosticTransport(t, "slow")
	events := make(chan string, 1)
	done := make(chan error, 1)
	go func() {
		_, err := ExchangeHandshake(tr, slog.New(slog.NewTextHandler(timeoutEventWriter{events}, nil)), 40*time.Millisecond)
		done <- err
	}()
	select {
	case event := <-events:
		if !strings.Contains(event, "timeout=40ms") {
			t.Fatalf("explicit handshake deadline ignored: %s", event)
		}
	case <-time.After(5 * time.Second):
		_ = tr.Close()
		<-done
		t.Fatal("explicit handshake deadline ignored")
	}
	if err := <-done; !errors.Is(err, ErrHandshakeTimeout) {
		t.Fatalf("timeout sentinel lost: %v", err)
	}
}

type timeoutEventWriter struct{ event chan string }

func (w timeoutEventWriter) Write(b []byte) (int, error) {
	select {
	case w.event <- string(b):
	default:
	}
	return len(b), nil
}
func TestHandshakeUsesCanonicalBudget(t *testing.T) {
	if handshakeTimeout != 10*time.Second {
		t.Fatal("production handshake budget changed")
	}
	tr := diagnosticTransport(t, "slow")
	events := make(chan string, 1)
	done := make(chan error, 1)
	started := time.Now()
	go func() {
		_, err := Handshake(tr, slog.New(slog.NewTextHandler(timeoutEventWriter{events}, nil)))
		done <- err
	}()
	select {
	case event := <-events:
		if time.Since(started) < 9*time.Second || !strings.Contains(event, "timeout=10s") {
			t.Fatalf("production handshake budget changed: %s", event)
		}
	case <-time.After(20 * time.Second):
		_ = tr.Close()
		<-done
		t.Fatal("production handshake budget changed")
	}
	if err := <-done; !errors.Is(err, ErrHandshakeTimeout) {
		t.Fatalf("timeout sentinel lost: %v", err)
	}
}
func TestHandshakeDiagnosticsRedacted(t *testing.T) {
	t.Setenv("WEFT_API_TOKEN", "phaseconfidentialtoken")
	tr := diagnosticTransport(t, "secret")
	var out bytes.Buffer
	_, err := ExchangeHandshake(tr, slog.New(slog.NewTextHandler(&out, nil)), 40*time.Millisecond)
	if strings.Contains(out.String(), "phaseconfidentialtoken") || strings.Contains(err.Error(), "phaseconfidentialtoken") {
		t.Fatalf("init diagnostics leaked injected secret: %v %s", err, out.String())
	}
}
