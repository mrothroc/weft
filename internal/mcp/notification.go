package mcp

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"runtime"
	"strings"
)

type notificationCommandRunner interface {
	Run(context.Context, string, ...string) error
}

type execNotificationCommandRunner struct{}

func (execNotificationCommandRunner) Run(ctx context.Context, name string, args ...string) error {
	return exec.CommandContext(ctx, name, args...).Run()
}

type desktopNotifier struct {
	runner notificationCommandRunner
	goos   string

	// enabled decides, at notification time, whether to actually raise the
	// notification. It is injected by the host (internal/app) so a daemon.yaml
	// written AFTER the session started is observed without a restart. A nil
	// predicate preserves the historical unconditional behaviour: the notifier
	// notifies whenever it is present, which is what tests that construct the
	// struct literally rely on.
	enabled func() (bool, error)
}

func newDesktopNotifier() *desktopNotifier {
	return &desktopNotifier{
		runner: execNotificationCommandRunner{},
		goos:   runtime.GOOS,
	}
}

// NewDesktopNotifierWithGate constructs the desktop notifier the host installs
// on the MCP daemon bridge. enabled is consulted on every notify() call (once
// per terminal task event), never cached: it is expected to re-read the daemon
// config cheaply, so a config written mid-session takes effect immediately.
// Assigning nil enabled means "always notify", which is how tests that build the
// notifier without a gate get the historical unconditional behaviour.
func NewDesktopNotifierWithGate(enabled func() (bool, error)) *desktopNotifier {
	n := newDesktopNotifier()
	n.enabled = enabled
	return n
}

// NotificationsEnabled reports whether this notifier would raise a
// notification right now, consulting the injected predicate. A nil receiver is
// disabled — a nil notifier cannot notify. A nil PREDICATE on a non-nil
// notifier means enabled (the historical unconditional behaviour: the notifier
// notifies whenever it is present). A predicate error is reported as disabled
// with the error surfaced, never silently treated as enabled. Exported so the
// host can exercise the same decision the bridge makes.
func (n *desktopNotifier) NotificationsEnabled() (bool, error) {
	if n == nil {
		return false, nil
	}
	if n.enabled == nil {
		return true, nil
	}
	return n.enabled()
}

func (n *desktopNotifier) notify(ctx context.Context, notification taskEventNotification) error {
	if n == nil {
		return nil
	}

	enabled, err := n.NotificationsEnabled()
	if err != nil {
		// A gate that cannot answer is not an enabled gate: fail closed and say
		// why rather than notifying on a guess.
		slog.Warn("desktop notification enablement check failed", "task_id", notification.TaskID, "error", err)
		return nil
	}
	if !enabled {
		return nil
	}

	switch n.goos {
	case "darwin":
		return n.sendMacDesktopNotification(ctx, notification)
	case "linux":
		return n.sendLinuxDesktopNotification(ctx, notification)
	default:
		return nil
	}
}

func (n *desktopNotifier) sendMacDesktopNotification(ctx context.Context, notification taskEventNotification) error {
	return n.runner.Run(ctx, "osascript", "-e", fmt.Sprintf(
		`display notification %q with title %q`,
		desktopNotificationBody(notification),
		"weft",
	))
}

func (n *desktopNotifier) sendLinuxDesktopNotification(ctx context.Context, notification taskEventNotification) error {
	return n.runner.Run(ctx, "notify-send", "weft", desktopNotificationBody(notification))
}

func desktopNotificationBody(notification taskEventNotification) string {
	title := strings.TrimSpace(notification.Title)
	if title == "" {
		title = notification.TaskID
	}

	body := fmt.Sprintf("%s %s", title, notification.Status)
	if duration := strings.TrimSpace(notification.Duration); duration != "" {
		body += fmt.Sprintf(" in %s", duration)
	}
	return body
}
