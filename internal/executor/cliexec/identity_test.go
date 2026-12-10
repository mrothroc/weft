package cliexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func assertPrivateEngineEvent(t *testing.T, ev iexecutor.Event, binary string, complete bool, evidenceCount int) {
	t.Helper()
	wire, err := json.Marshal(ev)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(wire), "private-engine-location-marker") || strings.Contains(string(wire), binary) {
		t.Errorf("configured executable leaked into event: %s", wire)
	}
	var evidence []iexecutor.Evidence
	if complete {
		event, ok := ev.(iexecutor.CompleteEvent)
		if !ok {
			t.Fatalf("expected completion, got %T", ev)
		}
		evidence = event.Evidence
	} else {
		event, ok := ev.(iexecutor.FailedEvent)
		if !ok {
			t.Fatalf("expected failure, got %T", ev)
		}
		if event.Reason == "" {
			t.Error("missing failure reason")
		}
		evidence = event.Evidence
	}
	if len(evidence) != evidenceCount {
		t.Fatalf("evidence count = %d, want %d", len(evidence), evidenceCount)
	}
	for i, item := range evidence {
		if item.Source != "test-engine" {
			t.Errorf("source = %q, want test-engine", item.Source)
		}
		wantType, wantContent := iexecutor.EvidenceTypeOutput, "fixture stdout"
		if i == 1 {
			wantType, wantContent = iexecutor.EvidenceTypeLogs, "fixture stderr"
		}
		if item.Type != wantType || item.Content != wantContent {
			t.Errorf("evidence = %+v", item)
		}
	}
}

func TestEngineIdentityEvents(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "private-engine-location-marker", "engine")
	pathErr := &os.PathError{Op: "fork/exec", Path: binary, Err: os.ErrPermission}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	for _, tc := range []struct {
		name     string
		class    execproc.Class
		err      error
		controls bool
		pump     bool
	}{
		{name: "start", class: execproc.StartError, err: pathErr},
		{name: "exit", class: execproc.ExitError, err: errors.New("exit status 7")},
		{name: "timeout", class: execproc.Timeout, err: errors.Join(context.DeadlineExceeded, pathErr)},
		{name: "cancel", class: execproc.Cancelled, err: errors.Join(context.Canceled, pathErr)},
		{name: "observation", class: execproc.ExitError, err: &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: pathErr}},
		{name: "observation-pump", class: execproc.ExitError, pump: true, err: &execproc.ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Err: pathErr}},
		{name: "controls", class: execproc.Success, controls: true},
		{name: "success", class: execproc.Success},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cli := &CLIExecutor{AdapterKind: "test-engine", Binary: binary}
			result := execproc.Result{Class: tc.class, Err: tc.err, Stdout: "fixture stdout", Stderr: "fixture stderr", Duration: time.Second}
			cli.logInvocation(Invocation{}, 0)
			ch := make(chan iexecutor.Event, 1)
			if tc.controls || tc.pump {
				if tc.controls {
					cli.CollectedControls = func(execproc.Result) ([]iexecutor.Event, error) { return nil, pathErr }
				}
				results := make(chan execproc.Result, 1)
				results <- result
				cli.pumpEvents(t.Context(), ch, "task", executor.NewRingBuffer(1024), results)
			} else {
				cli.emitTerminal(t.Context(), ch, "task", result)
				close(ch)
			}
			count := 0
			for event := range ch {
				count++
				evidenceCount := 2
				if tc.class == execproc.StartError {
					evidenceCount = 0
				}
				assertPrivateEngineEvent(t, event, binary, tc.name == "success", evidenceCount)
				if failure, ok := event.(iexecutor.FailedEvent); ok {
					want := map[string]string{
						"start":            "failed to start test-engine: fork/exec test-engine: permission denied",
						"exit":             "test-engine exited with error: exit status 7",
						"timeout":          "test-engine timed out after 1s: context deadline exceeded",
						"cancel":           "test-engine cancelled: context canceled",
						"observation":      "PROCESS_DRAIN_UNCONFIRMED",
						"observation-pump": "PROCESS_DRAIN_UNCONFIRMED",
						"controls":         "fork/exec test-engine: permission denied",
					}[tc.name]
					if !strings.Contains(failure.Reason, want) {
						t.Errorf("failure diagnostic lost: %q, want %q", failure.Reason, want)
					}
				}
			}
			if count != 1 {
				t.Fatalf("terminal count = %d", count)
			}
		})
	}
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry["engine"] != "test-engine" {
			t.Errorf("invocation engine = %v", entry["engine"])
		}
	}
}

func TestEngineIdentityRealStartAndExit(t *testing.T) {
	for _, mode := range []string{"missing", "permission", "exit", "success"} {
		t.Run(mode, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private-engine-location-marker")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(dir, "engine")
			if mode != "missing" {
				code := "0"
				if mode == "exit" {
					code = "7"
				}
				executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf 'fixture stdout'\nprintf 'fixture stderr' >&2\nexit "+code+"\n")
				if mode == "permission" {
					if err := os.Chmod(binary, 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			cli := &CLIExecutor{AdapterKind: "test-engine", Binary: binary, Stdin: true, Timeout: executortest.Timeout(), Verbosity: executor.VerbosityQuiet}
			events, err := cli.Execute(t.Context(), t.TempDir(), &iexecutor.Quest{Task: iexecutor.TaskIdentity{ID: "task"}})
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for event := range events {
				if _, ok := event.(iexecutor.ProgressEvent); ok {
					continue
				}
				count++
				evidenceCount := 0
				if mode == "exit" || mode == "success" {
					evidenceCount = 2
				}
				assertPrivateEngineEvent(t, event, binary, mode == "success", evidenceCount)
			}
			if count != 1 {
				t.Fatalf("terminal count = %d", count)
			}
		})
	}
}

func TestDiagnosticErrorPreservesCause(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "private-engine-location-marker", "quoted\"engine")
	cause := &os.PathError{Op: "fork/exec", Path: binary, Err: os.ErrPermission}
	diagnostic := NewDiagnostic("test-engine", binary)
	for _, original := range []error{cause, fmt.Errorf("starting %q: %w", binary, cause)} {
		safe := diagnostic.Error(original)
		var pathErr *os.PathError
		if !errors.Is(safe, os.ErrPermission) || !errors.As(safe, &pathErr) || pathErr != cause {
			t.Fatalf("cause changed: %v", safe)
		}
		if strings.Contains(safe.Error(), "private-engine-location-marker") || !strings.Contains(safe.Error(), "permission denied") {
			t.Fatalf("unsafe or incomplete diagnostic: %v", safe)
		}
	}
	if diagnostic.Error(nil) != nil {
		t.Fatal("nil error changed")
	}
}

func TestDiagnosticIdentityFallback(t *testing.T) {
	for _, tc := range []struct{ kind, binary, want string }{
		{"", "/private/engine", "engine"}, {"adapter", "/private/engine", "adapter"},
		{"/private/adapter", "/private/engine", "adapter"}, {"", "", "cli"}, {"", "/", "cli"}, {"..", "", "cli"},
	} {
		if got := NewDiagnostic(tc.kind, tc.binary).Identity; got != tc.want {
			t.Errorf("identity = %q, want %q", got, tc.want)
		}
	}
}

func TestEngineIdentityPreservesChildPaths(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "private-engine-location-marker", "engine")
	cli := &CLIExecutor{AdapterKind: "test-engine", Binary: binary}
	ch := make(chan iexecutor.Event, 1)
	cli.emitTerminal(t.Context(), ch, "task", execproc.Result{Class: execproc.ExitError, Err: errors.New("exit status 7"), Stdout: binary, Stderr: binary})
	event := (<-ch).(iexecutor.FailedEvent)
	if event.Evidence[0].Content != binary || event.Evidence[1].Content != binary || !strings.Contains(event.Reason, "stderr: "+binary) {
		t.Fatalf("child evidence changed: %+v", event)
	}
}

func TestEngineIdentityParentCancellationSilent(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cli := &CLIExecutor{AdapterKind: "test-engine", Binary: filepath.Join(t.TempDir(), "private-engine-location-marker", "engine")}
	events := make(chan iexecutor.Event, 1)
	result := execproc.Result{Class: execproc.Cancelled, Err: context.Canceled}
	cli.emitTerminal(ctx, events, "task", result)
	close(events)
	if event, ok := <-events; ok {
		t.Fatalf("parent cancellation emitted: %+v", event)
	}
	results := make(chan execproc.Result, 1)
	results <- result
	events = make(chan iexecutor.Event, 1)
	cli.pumpEvents(ctx, events, "task", executor.NewRingBuffer(1024), results)
	if event, ok := <-events; ok {
		t.Fatalf("parent cancellation pumped: %+v", event)
	}
}
