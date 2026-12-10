//go:build unix

package stdio

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
)

// The readiness event proves both processes exist before cancellation. These
// children remain in the group; deliberate setsid escapees are out of scope.
func TestLeaseLossKillsStdioProcessGroup(t *testing.T) {
	script := filepath.Join(t.TempDir(), "engine.sh")
	body := "#!/bin/sh\nread request\nsleep 60 &\nchild=$!\nprintf '{\"action\":\"progress\",\"task_id\":\"loss-group\",\"percentage\":1,\"message\":\"%s %s\"}\\n' \"$$\" \"$child\"\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	events, err := NewStdioExecutor(script).Execute(ctx, "", &executor.Quest{Task: executor.TaskIdentity{ID: "loss-group"}})
	if err != nil {
		t.Fatal(err)
	}
	var parent, child int
	select {
	case event := <-events:
		progress, ok := event.(executor.ProgressEvent)
		if !ok {
			t.Fatalf("readiness event = %T", event)
		}
		if _, err := fmt.Sscanf(progress.Message, "%d %d", &parent, &child); err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("engine readiness not observed")
	}
	if parent <= 0 || child <= 0 {
		t.Fatalf("invalid engine PIDs %d %d", parent, child)
	}
	t.Cleanup(func() { _ = syscall.Kill(parent, syscall.SIGKILL); _ = syscall.Kill(child, syscall.SIGKILL) })
	if err := syscall.Kill(child, 0); err != nil {
		t.Fatalf("child not alive at positive control: %v", err)
	}
	start := time.Now()
	cancel()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for events != nil {
		select {
		case _, ok := <-events:
			if !ok {
				events = nil
			}
		case <-deadline.C:
			t.Fatal("engine event stream did not close within cancellation bound")
		}
	}
	for syscall.Kill(parent, 0) != syscall.ESRCH || syscall.Kill(child, 0) != syscall.ESRCH {
		if time.Since(start) >= 5*time.Second {
			t.Fatalf("engine process group still alive after 5s: parent=%d child=%d", parent, child)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
