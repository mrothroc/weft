package app

import (
	"os"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// writeDaemonYAML writes .weft/daemon.yaml (creating .weft) under root.
func writeDaemonYAML(t *testing.T, root, content string) {
	t.Helper()
	weftDir := filepath.Join(root, ".weft")
	if err := os.MkdirAll(weftDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(weftDir, "daemon.yaml"), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// buildDepsForTest is the shared buildDaemonToolDeps call for the notifier arms.
func buildDepsForTest(t *testing.T, root string) mcp.DaemonToolDeps {
	t.Helper()
	deps, _, _ := buildDaemonToolDeps(root, "", mustExecutorRegistry(t), mcp.DispatchDeps{}, nil, nil, nil, nil, nil, runtimepath.Capture())
	return deps
}

// assertOnlyDaemonYAML pins the reader-never-creates rule: the mid-session
// re-read must not add anything to .weft.
func assertOnlyDaemonYAML(t *testing.T, root string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, ".weft"))
	if err != nil {
		t.Fatalf("read .weft: %v", err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if len(names) != 1 || names[0] != "daemon.yaml" {
		t.Fatalf("the config re-read created or removed entries: .weft contains %v, want [daemon.yaml]", names)
	}
}

// TestBuildDaemonToolDeps_DesktopNotifierReflectsMidSessionConfigChange is the
// positive control for the stale-boot-gate defect: a `.weft/daemon.yaml` written
// AFTER the MCP session started must be observed by that same session.
//
// Arm 1: boot with desktop explicitly disabled, enable it mid-session, and the
// session's (unconditionally attached) notifier must report enabled.
func TestBuildDaemonToolDeps_DesktopNotifierReflectsMidSessionConfigChange(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // isolate mergeGlobalExecutors

	root := t.TempDir()

	// Boot with desktop notifications explicitly disabled.
	writeDaemonYAML(t, root, "notifications:\n  desktop: false\n")
	deps := buildDepsForTest(t, root)

	// Mid-session: the operator enables desktop notifications.
	writeDaemonYAML(t, root, "notifications:\n  desktop: true\n")

	// The session must observe the new value without a restart: the notifier is
	// attached unconditionally and decides at notification time.
	if deps.DesktopNotifier == nil {
		t.Fatalf("STALE_BOOT_GATE: desktop enabled in daemon.yaml after boot but the session has no notifier")
	}
	enabled, err := deps.DesktopNotifier.NotificationsEnabled()
	if err != nil {
		t.Fatalf("NotificationsEnabled: %v", err)
	}
	if !enabled {
		t.Fatalf("STALE_BOOT_GATE: desktop enabled in daemon.yaml after boot but the session still reports disabled")
	}
	assertOnlyDaemonYAML(t, root)
}

// TestBuildDaemonToolDeps_DesktopNotifierObservesMidSessionDisable is the same
// defect in the reverse direction: a session booted with notifications on must
// stop notifying once the operator disables them mid-session.
func TestBuildDaemonToolDeps_DesktopNotifierObservesMidSessionDisable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	root := t.TempDir()
	writeDaemonYAML(t, root, "notifications:\n  desktop: true\n")
	deps := buildDepsForTest(t, root)

	writeDaemonYAML(t, root, "notifications:\n  desktop: false\n")

	enabled, err := deps.DesktopNotifier.NotificationsEnabled()
	if err != nil {
		t.Fatalf("NotificationsEnabled: %v", err)
	}
	if enabled {
		t.Fatalf("STALE_BOOT_SNAPSHOT: desktop disabled in daemon.yaml after boot but the session still reports enabled")
	}
	assertOnlyDaemonYAML(t, root)
}

// TestBuildDaemonToolDeps_DesktopNotifierAbsentConfigFollowsDefault pins the
// live default: with no daemon.yaml the session notifies (DefaultConfig has
// desktop=true), and the reader must NOT create the file it failed to find.
func TestBuildDaemonToolDeps_DesktopNotifierAbsentConfigFollowsDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	root := t.TempDir()
	deps := buildDepsForTest(t, root)

	enabled, err := deps.DesktopNotifier.NotificationsEnabled()
	if err != nil {
		t.Fatalf("NotificationsEnabled: %v", err)
	}
	if !enabled {
		t.Fatalf("desktop notifications default to true, but the notifier reports disabled with no daemon.yaml")
	}
	if _, statErr := os.Stat(filepath.Join(root, ".weft", "daemon.yaml")); !os.IsNotExist(statErr) {
		t.Fatalf("reader-never-creates violated: .weft/daemon.yaml now exists (stat err=%v)", statErr)
	}
	if _, statErr := os.Stat(filepath.Join(root, ".weft")); !os.IsNotExist(statErr) {
		t.Fatalf("reader-never-creates violated: the .weft directory itself was created (stat err=%v)", statErr)
	}
}

// TestBuildDaemonToolDeps_DesktopNotifierMalformedConfigFailsClosed pins that a
// daemon.yaml that becomes unparseable mid-session does NOT raise
// notifications: the error is surfaced and the gate fails closed rather than
// defaulting to enabled.
func TestBuildDaemonToolDeps_DesktopNotifierMalformedConfigFailsClosed(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	root := t.TempDir()
	writeDaemonYAML(t, root, "notifications:\n  desktop: true\n")
	deps := buildDepsForTest(t, root)

	// Mid-session corruption (unterminated flow sequence).
	writeDaemonYAML(t, root, "notifications: [oops\n")

	enabled, err := deps.DesktopNotifier.NotificationsEnabled()
	if err == nil {
		t.Fatalf("malformed daemon.yaml must surface an error; got enabled=%v err=nil", enabled)
	}
	if enabled {
		t.Fatalf("malformed daemon.yaml must fail closed (disabled), got enabled=true")
	}
	assertOnlyDaemonYAML(t, root)
}

// TestBuildDaemonToolDeps_DesktopNotifierBootsThroughMalformedConfig pins the
// same stale-boot-gate defect on the ERROR arm: a session that boots while
// daemon.yaml is unparseable must still get a notifier, so that repairing the
// file mid-session is observed without a restart.
func TestBuildDaemonToolDeps_DesktopNotifierBootsThroughMalformedConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	root := t.TempDir()

	// Boot with the file present but unparseable.
	writeDaemonYAML(t, root, "notifications: [\n")
	deps := buildDepsForTest(t, root)

	// Mid-session: the operator repairs the file and enables notifications.
	writeDaemonYAML(t, root, "notifications:\n  desktop: true\n")

	if deps.DesktopNotifier == nil {
		t.Fatalf("STALE_BOOT_ERROR_GATE: daemon.yaml was malformed at boot but the session has no notifier, so repairing it mid-session can never be observed")
	}
	enabled, err := deps.DesktopNotifier.NotificationsEnabled()
	if err != nil {
		t.Fatalf("NotificationsEnabled: %v", err)
	}
	if !enabled {
		t.Fatalf("STALE_BOOT_ERROR_GATE: daemon.yaml repaired and enabled mid-session but the session still reports disabled")
	}
	assertOnlyDaemonYAML(t, root)
}
