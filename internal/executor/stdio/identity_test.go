package stdio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestEngineIdentityStartErrorAndLogs(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "private-engine-location-marker", "missing")
	_, err := NewStdioExecutor(binary).Execute(t.Context(), t.TempDir(), &executor.Quest{Task: executor.TaskIdentity{ID: "task"}})
	var pathErr *os.PathError
	if !errors.As(err, &pathErr) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("start error classification lost: %v", err)
	}
	if strings.Contains(err.Error(), "private-engine-location-marker") || !strings.Contains(err.Error(), "stdio") {
		t.Fatalf("unsafe error: %v", err)
	}
	logs := captureSlog(t, func() {
		deprecatedModelAsBinary(executor.ExecutorConfig{Model: binary, Name: "external"})
		drainStderr(&errReader{data: []byte("fixture stderr"), err: &os.PathError{Op: "read", Path: binary, Err: os.ErrPermission}}, binary, "task")
	})
	if strings.Contains(logs, "private-engine-location-marker") || !strings.Contains(logs, "binary=stdio") || !strings.Contains(logs, "model=stdio") || !strings.Contains(logs, "permission denied") {
		t.Fatalf("unsafe or incomplete logs: %s", logs)
	}
}

func TestEngineIdentityOversizeFrameLog(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private-engine-location-marker")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nawk 'BEGIN{for(i=0;i<4096;i++)printf \"%4096s\", \"x\";print \"x\"}'\n")
	logs := captureSlog(t, func() {
		ctx, cancel := context.WithTimeout(t.Context(), executortest.Timeout())
		defer cancel()
		events, err := NewStdioExecutor(binary).Execute(ctx, t.TempDir(), &executor.Quest{Task: executor.TaskIdentity{ID: "task"}})
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for event := range events {
			failure, ok := event.(executor.FailedEvent)
			if !ok || !strings.Contains(failure.Reason, "FRAME_TOO_LARGE") || strings.Contains(failure.Reason, "private-engine-location-marker") {
				t.Fatalf("unexpected event: %+v", event)
			}
			count++
		}
		if count != 1 {
			t.Fatalf("failure count = %d", count)
		}
	})
	if strings.Contains(logs, "private-engine-location-marker") || !strings.Contains(logs, "binary=stdio") {
		t.Fatalf("unsafe stdout frame log: %s", logs)
	}
}
