package executor

import (
	"context"
	"log/slog"
	"time"
)

// OutputTailer exposes the latest bounded stdout/stderr captured from a
// running engine. Implementations must be safe for concurrent reads.
type OutputTailer interface {
	OutputTail() string
}

// OutputReporter persists in-progress executor output for coordinator
// inspection while a task is still leased.
type OutputReporter interface {
	ReportOutput(ctx context.Context, leaseToken string, output string) error
}

// OutputFlushInterval controls how often in-progress executor output is pushed
// to the TaskSource when both OutputTailer and OutputReporter are available.
// Kept as a package-level var intentionally for simplicity — it applies
// uniformly to all runtimes and is easily overridable in tests.
var OutputFlushInterval = 30 * time.Second

// stageOutputString extracts a string from StageOutput.Data if possible.
func stageOutputString(data any) string {
	if data == nil {
		return ""
	}
	if s, ok := data.(string); ok {
		return s
	}
	return ""
}

// StartOutputFlushLoop periodically persists a bounded tail of executor output
// while a task is still running. It is a no-op when the engine or task source
// does not support live output.
func StartOutputFlushLoop(ctx context.Context, leaseToken string, engine RuntimeEngine, taskSource TaskSource, interval time.Duration) func() {
	if CheckRunAuthority(ctx, nil) != nil {
		return func() {}
	}
	tailer, ok := engine.(OutputTailer)
	if !ok {
		return func() {}
	}
	reporter, ok := taskSource.(OutputReporter)
	if !ok || interval <= 0 {
		return func() {}
	}

	flushCtx, cancel := context.WithCancel(ctx)
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		// Track the last-sent tail to avoid redundant flushes. OutputTail()
		// returns a bounded ring-buffer snapshot, so we send the full tail
		// each time it changes. This is intentional: the tail is already
		// bounded (typically 64KB) and sending the full snapshot keeps the
		// protocol idempotent — the receiver can always replace its state
		// rather than needing ordered delta assembly.
		last := ""
		for {
			select {
			case <-flushCtx.Done():
				return
			case <-ticker.C:
				if CheckRunAuthority(flushCtx, nil) != nil {
					return
				}
				output := tailer.OutputTail()
				if CheckRunAuthority(flushCtx, nil) != nil {
					return
				}
				if output == "" || output == last {
					continue
				}
				if err := reporter.ReportOutput(flushCtx, leaseToken, output); err != nil {
					if CheckRunAuthority(flushCtx, err) != nil {
						return
					}
					slog.Debug("output flush failed", "error", err)
					continue
				}
				last = output
			}
		}
	}()

	return cancel
}
