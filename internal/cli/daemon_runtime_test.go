package cli

import "testing"

func TestDefaultDaemonRunnerWired(t *testing.T) {
	if DaemonRunner == nil {
		t.Fatal("DaemonRunner must be wired by default")
	}
}
