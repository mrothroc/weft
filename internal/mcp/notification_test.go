package mcp

import (
	"context"
	"fmt"
	"runtime"
	"testing"
)

type mockNotificationRunner struct {
	name string
	args []string
}

func (m *mockNotificationRunner) Run(_ context.Context, name string, args ...string) error {
	m.name = name
	m.args = append([]string(nil), args...)
	return nil
}

func TestDesktopNotification(t *testing.T) {
	runner := &mockNotificationRunner{}
	notifier := &desktopNotifier{
		runner: runner,
		goos:   runtime.GOOS,
	}

	err := notifier.notify(context.Background(), taskEventNotification{
		TaskID:   "task-123",
		Title:    "Desktop notification hook on task completion",
		Status:   "completed",
		Duration: "2m15s",
	})
	if err != nil {
		t.Fatalf("notify: %v", err)
	}

	body := "Desktop notification hook on task completion completed in 2m15s"

	switch runtime.GOOS {
	case "darwin":
		if runner.name != "osascript" {
			t.Fatalf("command = %q, want osascript", runner.name)
		}
		wantArgs := []string{"-e", fmt.Sprintf(`display notification %q with title %q`, body, "weft")}
		if len(runner.args) != len(wantArgs) {
			t.Fatalf("args len = %d, want %d (%v)", len(runner.args), len(wantArgs), runner.args)
		}
		for i := range wantArgs {
			if runner.args[i] != wantArgs[i] {
				t.Fatalf("arg[%d] = %q, want %q", i, runner.args[i], wantArgs[i])
			}
		}
	case "linux":
		if runner.name != "notify-send" {
			t.Fatalf("command = %q, want notify-send", runner.name)
		}
		wantArgs := []string{"weft", body}
		if len(runner.args) != len(wantArgs) {
			t.Fatalf("args len = %d, want %d (%v)", len(runner.args), len(wantArgs), runner.args)
		}
		for i := range wantArgs {
			if runner.args[i] != wantArgs[i] {
				t.Fatalf("arg[%d] = %q, want %q", i, runner.args[i], wantArgs[i])
			}
		}
	default:
		if runner.name != "" {
			t.Fatalf("command = %q, want none on %s", runner.name, runtime.GOOS)
		}
		if len(runner.args) != 0 {
			t.Fatalf("args = %v, want none on %s", runner.args, runtime.GOOS)
		}
	}
}
