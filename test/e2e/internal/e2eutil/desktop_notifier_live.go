package e2eutil

import (
	"os"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// writeDaemonNotifications rewrites .weft/daemon.yaml mid-session, preserving
// the base executors/worker config (workerConfigYAML) and appending the
// requested notifications block. It never uses UPDATE on a store — it is a
// config file, which is exactly the surface under test.
func WriteDaemonNotifications(t *testing.T, root, desktop string) {
	t.Helper()
	WriteDaemonConfig(t, root, WorkerConfigYAML()+"notifications:\n  desktop: "+desktop+"\n")
}

// writeNotifyShim installs an executable shell script that records its argv to
// logPath. The host's execNotificationCommandRunner never sets cmd.Stdin, so
// reading stdin to EOF is safe; we only need argv. `$*` is enough to observe the
// invocation and its notification body.
func WriteNotifyShim(t *testing.T, path, logPath string) {
	t.Helper()
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"" + logPath + "\"\n"
	if err := execproc.WriteExecutable(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write notify shim %s: %v", path, err)
	}
}

// readNotifyLog returns the shim log lines (empty when the file is absent).
func ReadNotifyLog(t *testing.T, logPath string) []string {
	t.Helper()
	data, err := os.ReadFile(logPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatalf("read notify log: %v", err)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

// waitForNotifyMatching polls until a log line contains any of the given
// substrings (want=true) or until the deadline (want=false), failing early when
// an unwanted line appears. No fixed sleep is an assertion.
func WaitForNotifyMatching(t *testing.T, logPath string, want bool, needles []string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		for _, line := range ReadNotifyLog(t, logPath) {
			for _, needle := range needles {
				if needle != "" && strings.Contains(line, needle) {
					if !want {
						t.Fatalf("desktop notification shim was called for %q but should not have been; log line: %s", needle, line)
					}
					t.Logf("desktop notification shim called: %s", line)
					return
				}
			}
		}
		if time.Now().After(deadline) {
			if want {
				t.Fatalf("desktop notification shim was never called for any of %v within %s (log=%v)", needles, timeout, ReadNotifyLog(t, logPath))
			}
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
}
