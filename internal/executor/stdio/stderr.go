package stdio

import (
	"errors"
	"io"
	"log/slog"
	"wefthq.dev/weft/internal/redaction"
	"wefthq.dev/weft/internal/worker/logsink"

	"wefthq.dev/weft/internal/executor/cliexec"
)

// stderrCap is the maximum number of bytes drainStderr will retain from
// a subprocess's sanitized stderr stream. Later bytes are drained without retention;
// the cap protects the daemon from a pathological executor emitting
// unbounded stderr. Sized to match the stdout scanner's per-line buffer.
const stderrCap = 1 << 20 // 1 MiB

// drainStderr drains r to EOF, sanitizes original bytes, and retains at most
// stderrCap safe bytes. Reaching the diagnostic cap never stops pipe drainage.
// It returns the captured
// buffer. A non-EOF read error is logged via slog at Warn (the buffer may
// be truncated past the byte where the error fired); the caller still
// receives whatever bytes the reader produced before the failure. The
// adapter identity and taskID are recorded in the log entry so
// operators can correlate truncation against a specific dispatch.
//
// Factored out of Execute so the truncation-on-error path is unit-testable
// against a synthetic reader without spinning a real subprocess.
func drainStderr(r io.Reader, binaryPath, taskID string, visible ...io.Writer) []byte {
	stream, admissionErr := redaction.NewDiagnosticStream()
	var buf []byte
	visibleFailed := false
	retain := func(safe string) {
		if len(visible) > 0 && visible[0] != nil && !visibleFailed {
			if _, err := io.WriteString(visible[0], safe); err != nil {
				visibleFailed = true
				logsink.FailCapture()
			}
		}

		if len(buf) < stderrCap {
			remaining := stderrCap - len(buf)
			if len(safe) > remaining {
				safe = safe[:remaining]
			}
			buf = append(buf, safe...)
		}
	}
	var err error
	block := make([]byte, 32<<10)
	for {
		var n int
		n, err = r.Read(block)
		if n > 0 && admissionErr == nil {
			stream.UpdateMatcher(redaction.Issued.Matcher())
			for _, safe := range stream.Push(string(block[:n])) {
				retain(safe)
			}
		}
		if err != nil {
			break
		}
	}
	if admissionErr == nil {
		stream.UpdateMatcher(redaction.Issued.Matcher())
		for _, safe := range stream.Finish() {
			retain(safe)
		}
	} else {
		retain(redaction.DiagnosticUnavailable)
	}

	if err != nil && !errors.Is(err, io.EOF) {
		slog.Warn("stdio executor: stderr read error (buffer may be truncated)",
			"binary", cliexec.NewDiagnostic("stdio", binaryPath).Identity,
			"task_id", taskID,
			"bytes_read", len(buf),
			"error", cliexec.NewDiagnostic("stdio", binaryPath).Error(err),
		)
	}
	return buf
}
