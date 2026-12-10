package stdio

import (
	"bytes"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/redaction"
)

func TestStdioStderrSharedBeforeFailedEvent(t *testing.T) {
	t.Setenv("WEFT_API_TOKEN", "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	script := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, script, "#!/bin/sh\nprintf 'before IJKLMNOP STUVWXYZ after\\n' >&2\nexit 7\n")
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, script)
	r, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	safe := drainStderr(r, script, "task")
	err = cmd.Wait()
	event := waitFailure(err, "task", string(safe))
	if event == nil || strings.Contains(event.Reason, "IJKLMNOP") || strings.Contains(event.Reason, "STUVWXYZ") || !strings.Contains(event.Reason, "[REDACTED]") {
		t.Fatalf("stderr reached public failure event: %+v", event)
	}
}
func TestStdioStderrContinuesDrainAfterDiagnosticCap(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	marker := filepath.Join(t.TempDir(), "complete")
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", `dd if=/dev/zero bs=4096 count=600 >&2 2>/dev/null; printf done > "$1"; exit 7`, "stderr-fixture", marker)
	r, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var visible bytes.Buffer
	safe := drainStderr(r, "fixture", "task", &visible)
	err = cmd.Wait()
	if ctx.Err() != nil || cmd.ProcessState.ExitCode() != 7 {
		t.Fatalf("diagnostic cap stopped pipe drainage: %v", err)
	}
	if b, err := os.ReadFile(marker); err != nil || string(b) != "done" {
		t.Fatal("tail producer receipt missing", err)
	}
	if visible.Len() != 600*4096 {
		t.Fatalf("visible stderr lost beyond diagnostic cap: %d", visible.Len())
	}
	if len(safe) != stderrCap || !bytes.Equal(safe, make([]byte, stderrCap)) {
		t.Fatal("diagnostic cap/output changed")
	}
}

type refreshingDiagnosticReader struct{ step int }

func (r *refreshingDiagnosticReader) Read(p []byte) (int, error) {
	r.step++
	switch r.step {
	case 1:
		return copy(p, []byte("ordinary ")), nil
	case 2:
		fragment := strings.Repeat("\x81", redaction.MinEnvValueLen)
		if err := redaction.Issued.Admit("\x80" + fragment + "\x82"); err != nil {
			return 0, err
		}
		return copy(p, fragment+" after\n"), nil
	default:
		return 0, io.EOF
	}
}
func TestStdioStderrRefreshUpdatesSharedClassification(t *testing.T) {
	safe := drainStderr(&refreshingDiagnosticReader{}, "fixture", "task")
	if got, want := string(safe), "ordinary "+redaction.Marker+" after\n"; got != want {
		t.Fatalf("live inventory refresh produced %q, want %q", got, want)
	}
}
