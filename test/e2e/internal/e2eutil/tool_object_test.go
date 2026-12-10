package e2eutil

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// TestToolObjectEmptyContentHelperProcess is the child body for
// TestToolObjectEmptyContentFailsNotPanics. With the sentinel unset it is an
// ordinary no-op test; the parent re-execs this same test binary with
// -test.run selecting it so the helper can call t.Fatal (or panic) in a child.
func TestToolObjectEmptyContentHelperProcess(t *testing.T) {
	mode := os.Getenv("WEFT_TEST_TOOL_OBJECT_CHILD")
	if mode == "" {
		return
	}
	payload := `{"content":[]}`
	if mode == "error" {
		payload = `{"content":[],"isError":true}`
	}
	ToolObject(t, json.RawMessage(payload))
}

// TestToolObjectEmptyContentFailsNotPanics proves an empty tool result fails
// with the descriptive "tool result has no content" message instead of an
// unchecked Content[0] index panic. It covers both an empty success and an
// empty error result.
func TestToolObjectEmptyContentFailsNotPanics(t *testing.T) {
	for _, mode := range []string{"success", "error"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			// #nosec G702 -- this invokes the current test binary with a fixed helper selector.
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestToolObjectEmptyContentHelperProcess$")
			cmd.Env = append(os.Environ(), "WEFT_TEST_TOOL_OBJECT_CHILD="+mode)
			out, err := cmd.CombinedOutput()
			if err == nil {
				t.Fatalf("child succeeded, want a fatal failure; output:\n%s", out)
			}
			text := string(out)
			if strings.Contains(text, "panic:") || strings.Contains(text, "index out of range") {
				t.Fatalf("helper panicked instead of failing with a message:\n%s", text)
			}
			if !strings.Contains(text, "tool result has no content") {
				t.Fatalf("helper output missing descriptive failure message:\n%s", text)
			}
		})
	}
}
