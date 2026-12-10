package opencode

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"wefthq.dev/weft/internal/executor"
)

func TestCharacterization_TimeoutEmitsFailedEvent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses /bin/sh")
	}

	dir := t.TempDir()
	script := filepath.Join(dir, "slow-opencode")
	content := `#!/bin/sh
sleep 30
`
	if err := os.WriteFile(script, []byte(content), 0755); err != nil {
		t.Fatal(err)
	}

	exec := NewExecutor(Config{
		BinaryPath: script,
		Timeout:    300 * time.Millisecond,
	})

	start := time.Now()
	ch, err := exec.Execute(context.Background(), "", minimalQuest())
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var events []executor.Event
	for ev := range ch {
		events = append(events, ev)
	}
	elapsed := time.Since(start)

	if elapsed > 10*time.Second {
		t.Fatalf("Execute did not return promptly after timeout; elapsed=%v", elapsed)
	}

	// The shared cliexec/execproc primitive now classifies a spec-level timeout
	// as a terminal FailedEvent delivered via resultCh, so callers waiting on the
	// channel always receive a terminal signal instead of a bare channel close.
	// See cliexec's TestCLIExecutor_TimeoutEmitsFailedEvent for the primitive
	// contract this adapter inherits.
	var terminal executor.Event
	for _, ev := range events {
		switch ev.(type) {
		case executor.CompleteEvent, executor.FailedEvent:
			terminal = ev
		}
	}
	if terminal == nil {
		t.Fatalf("timeout should emit a terminal event; got events=%+v", events)
	}
	if _, ok := terminal.(executor.FailedEvent); !ok {
		t.Fatalf("timeout should emit a FailedEvent; got %T: %+v", terminal, terminal)
	}
}
