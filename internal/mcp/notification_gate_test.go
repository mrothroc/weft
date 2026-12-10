package mcp

import (
	"context"
	"errors"
	"testing"
)

// countingNotificationRunner records how many times the notification command
// would have been exec'd. Distinct from mockNotificationRunner (which captures
// the last invocation) so the existing notification_test.go stays untouched.
type countingNotificationRunner struct {
	calls int
}

func (c *countingNotificationRunner) Run(context.Context, string, ...string) error {
	c.calls++
	return nil
}

// TestDesktopNotifierGate pins the injected enablement predicate contract:
// false suppresses the exec, true allows exactly one, an error fails closed and
// is surfaced, and a predicate that flips between events is consulted per
// event rather than cached.
func TestDesktopNotifierGate(t *testing.T) {
	notification := taskEventNotification{TaskID: "task-1", Status: "completed"}

	t.Run("predicate false does not run the command", func(t *testing.T) {
		runner := &countingNotificationRunner{}
		n := &desktopNotifier{runner: runner, goos: "darwin", enabled: func() (bool, error) { return false, nil }}

		if err := n.notify(context.Background(), notification); err != nil {
			t.Fatalf("notify: %v", err)
		}
		if runner.calls != 0 {
			t.Fatalf("runner calls = %d, want 0 when the gate is disabled", runner.calls)
		}
	})

	t.Run("predicate true runs the command once", func(t *testing.T) {
		runner := &countingNotificationRunner{}
		n := &desktopNotifier{runner: runner, goos: "darwin", enabled: func() (bool, error) { return true, nil }}

		if err := n.notify(context.Background(), notification); err != nil {
			t.Fatalf("notify: %v", err)
		}
		if runner.calls != 1 {
			t.Fatalf("runner calls = %d, want 1 when the gate is enabled", runner.calls)
		}
		enabled, err := n.NotificationsEnabled()
		if err != nil || !enabled {
			t.Fatalf("NotificationsEnabled() = (%v, %v), want (true, nil)", enabled, err)
		}
	})

	t.Run("predicate error fails closed and is not treated as enabled", func(t *testing.T) {
		sentinel := errors.New("daemon.yaml unreadable")
		runner := &countingNotificationRunner{}
		n := &desktopNotifier{runner: runner, goos: "darwin", enabled: func() (bool, error) { return false, sentinel }}

		if err := n.notify(context.Background(), notification); err != nil {
			t.Fatalf("notify must not surface the predicate error as an exec error: %v", err)
		}
		if runner.calls != 0 {
			t.Fatalf("runner calls = %d, want 0 when the gate errors (fail closed)", runner.calls)
		}
		if _, err := n.NotificationsEnabled(); !errors.Is(err, sentinel) {
			t.Fatalf("NotificationsEnabled() err = %v, want the predicate error surfaced", err)
		}
	})

	t.Run("predicate flips between events and is re-consulted", func(t *testing.T) {
		enabledNow := false
		runner := &countingNotificationRunner{}
		n := &desktopNotifier{runner: runner, goos: "darwin", enabled: func() (bool, error) { return enabledNow, nil }}

		if err := n.notify(context.Background(), notification); err != nil {
			t.Fatalf("notify (disabled): %v", err)
		}
		enabledNow = true // simulate daemon.yaml rewritten mid-session
		if err := n.notify(context.Background(), notification); err != nil {
			t.Fatalf("notify (enabled): %v", err)
		}
		if runner.calls != 1 {
			t.Fatalf("runner calls = %d, want exactly 1 (the second event, after the flip)", runner.calls)
		}
	})

	t.Run("nil notifier reports disabled", func(t *testing.T) {
		var n *desktopNotifier
		enabled, err := n.NotificationsEnabled()
		if err != nil {
			t.Fatalf("NotificationsEnabled on a nil notifier: %v", err)
		}
		if enabled {
			t.Fatalf("NotificationsEnabled on a nil notifier = true, want false (a nil notifier cannot notify)")
		}
	})

	t.Run("nil predicate keeps the historical unconditional behaviour", func(t *testing.T) {
		runner := &countingNotificationRunner{}
		n := &desktopNotifier{runner: runner, goos: "darwin"} // no gate, as notification_test.go constructs it

		if err := n.notify(context.Background(), notification); err != nil {
			t.Fatalf("notify: %v", err)
		}
		if runner.calls != 1 {
			t.Fatalf("runner calls = %d, want 1 with no gate (unconditional)", runner.calls)
		}
	})
}
