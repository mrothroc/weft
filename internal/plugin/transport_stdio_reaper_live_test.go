package plugin

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// TestPluginReaperKeepsLivePluginStderr proves the reaper's stderr bound starts
// only after the plugin exits. A live plugin that stays silent past
// StdioWaitDelay and then writes to stderr must survive and have its line reach
// diagnostics, whether or not StartReadLoop has started.
func TestPluginReaperKeepsLivePluginStderr(t *testing.T) {
	const line = "late-live-stderr-diagnostic"
	binary := buildLifecyclePlugin(t, fmt.Sprintf(`package main

import (
	"fmt"
	"os"
	"time"
)

func main() {
	if os.Getenv("WEFT_REAPER_LIVE_TEST") == "" {
		return
	}
	time.Sleep(%d * time.Millisecond)
	fmt.Fprintln(os.Stderr, %q)
	time.Sleep(time.Hour)
}
`, (execproc.StdioWaitDelay+time.Second).Milliseconds(), line))

	for _, tc := range []struct {
		name          string
		startReadLoop bool
	}{
		{name: "before read loop"},
		{name: "after read loop", startReadLoop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			transport := NewStdioTransportNamed(binary, "reaper-live-stderr")
			transport.SetEnv("WEFT_REAPER_LIVE_TEST", "1")
			if err := transport.StartWithTimeout(500 * time.Millisecond); err != nil {
				t.Fatalf("start: %v", err)
			}
			t.Cleanup(func() {
				if transport.cmd != nil && transport.cmd.Process != nil {
					_ = transport.cmd.Process.Kill()
				}
				_ = transport.Close()
			})
			if tc.startReadLoop {
				transport.StartReadLoop()
			}

			deadline := time.Now().Add(execproc.StdioWaitDelay + 8*time.Second)
			for {
				if strings.Contains(string(transport.Stderr()), line) {
					break
				}
				if !processAlive(transport.cmd.Process) {
					t.Fatalf("live plugin died after staying silent past StdioWaitDelay; stderr=%q", string(transport.Stderr()))
				}
				if time.Now().After(deadline) {
					t.Fatalf("stderr line %q did not reach diagnostics; stderr=%q", line, string(transport.Stderr()))
				}
				time.Sleep(10 * time.Millisecond)
			}

			select {
			case <-transport.waitDone:
				t.Fatalf("reaper observed exit for live plugin; waitErr=%v", transport.waitErr)
			default:
			}
			if !processAlive(transport.cmd.Process) {
				t.Fatal("live plugin stopped after writing stderr past StdioWaitDelay")
			}
		})
	}
}
