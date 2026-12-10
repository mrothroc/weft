package cli

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/cliexec"
)

func TestCLIExecutor_EmitsProgressOutputWhileRunning(t *testing.T) {
	shPath, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("sh not available")
	}

	e := &cliexec.CLIExecutor{
		Binary:    shPath,
		Args:      []string{"-c", "printf 'partial output\\n'; sleep 0.6; printf 'final output\\n'"},
		Stdin:     true,
		Verbosity: executor.VerbosityQuiet,
	}

	quest := &iexecutor.Quest{}
	quest.Task.ID = "task-1"
	quest.Task.Description = "test"

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	events, err := e.Execute(ctx, "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var sawProgress bool
	for event := range events {
		switch ev := event.(type) {
		case iexecutor.ProgressEvent:
			if ev.Output != "" {
				sawProgress = true
			}
		case iexecutor.CompleteEvent:
			if len(ev.Evidence) == 0 {
				t.Fatal("complete event missing evidence")
			}
		}
	}

	if !sawProgress {
		t.Fatal("expected progress event with output tail before completion")
	}
}
