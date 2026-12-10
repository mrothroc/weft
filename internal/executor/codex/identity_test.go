package codex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestEngineIdentityFailureRendering(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "private-engine-location-marker", "engine")
	adapter := NewCodexExecutor(CodexConfig{BinaryPath: binary})
	for _, class := range []execproc.Class{execproc.StartError, execproc.Timeout, execproc.Cancelled, execproc.Class(-1), execproc.Success} {
		t.Run(fmt.Sprint(class), func(t *testing.T) {
			cause := &os.PathError{Op: "fork/exec", Path: binary, Err: os.ErrPermission}
			result := execproc.Result{Class: class, Err: cause}
			events := []executor.Event{adapter.eventFromResult("task", result)}
			if len(events) != 1 {
				t.Fatalf("events = %v", events)
			}
			wire, err := json.Marshal(events[0])
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(wire), "private-engine-location-marker") {
				t.Fatalf("path leaked: %s", wire)
			}
			failure, ok := events[0].(executor.FailedEvent)
			if !ok || failure.Reason == "" {
				t.Fatalf("failure missing: %s", wire)
			}
			if class != execproc.Success && !strings.Contains(failure.Reason, "permission denied") {
				t.Fatalf("OS diagnostic lost: %s", wire)
			}
		})
	}
}

func TestEngineIdentityInvocationLog(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "private-engine-location-marker", "missing")
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	events, err := NewCodexExecutor(CodexConfig{BinaryPath: binary}).Execute(t.Context(), t.TempDir(), testQuest())
	if err != nil {
		t.Fatal(err)
	}
	for range events {
	}
	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logs.Bytes()), &entry); err != nil {
		t.Fatal(err)
	}
	if entry["binary"] != "codex" {
		t.Fatalf("invocation binary = %v", entry["binary"])
	}
}

func TestEngineIdentityNativeFailureEvidence(t *testing.T) {
	for _, mode := range []string{"controls", "start"} {
		t.Run(mode, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "private-engine-location-marker")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			binary := filepath.Join(dir, "engine")
			if mode == "controls" {
				executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf 'invalid native record\\n'\nprintf 'fixture stderr' >&2\n")
			}
			adapter, err := NewAdapterFactory(func(string) (string, error) { return binary, nil })(sessionConfig())
			if err != nil {
				t.Fatal(err)
			}
			events, err := adapter.Execute(t.Context(), t.TempDir(), testQuest())
			if err != nil {
				t.Fatal(err)
			}
			failures := 0
			for event := range events {
				failure, ok := event.(executor.FailedEvent)
				if !ok {
					t.Fatalf("expected failure, got %T", event)
				}
				failures++
				wire, err := json.Marshal(event)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(wire), "private-engine-location-marker") {
					t.Fatalf("path leaked: %s", wire)
				}
				if len(failure.Evidence) == 0 {
					t.Fatalf("missing evidence: %s", wire)
				}
				for _, item := range failure.Evidence {
					if item.Source != "codex" {
						t.Errorf("source = %q", item.Source)
					}
				}
			}
			if failures != 1 {
				t.Fatalf("failures = %d", failures)
			}
		})
	}
}
