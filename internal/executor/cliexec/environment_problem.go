package cliexec

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	coreexecutor "wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/redaction"
)

// EnvironmentProblemInstruction is the single composed-prompt sentence that
// tells an engine the report exists and when to use it.
const EnvironmentProblemInstruction = "Report an environment problem only when a required tool, credential, or workspace precondition is missing from the host: print one line `ENVIRONMENT_PROBLEM/v1 <kind> <detail>` with kind `missing_input`, `credential`, `tool_failure`, or `other` and a detail safe to share."

// ImplementationVerificationInstruction qualifies the shared managed preamble
// by activity because composition also serves design and review turns.
const ImplementationVerificationInstruction = "When implementing changes, run scoped tests for the behavior you changed. In workflows with verification, leave the full suite and end-to-end (e2e) tests to the runner's verification gate outside the engine sandbox. The workflow determines which checks run.\n" +
	"Sandbox denials of process census, loopback binding or fixture temporary directory creation are not host environment problems. Describe skipped checks in your summary without emitting an environment report for sandbox restrictions alone. Report actual test failures accurately. If the work is complete, finish normally so the runner can evaluate it."

// EnvironmentProblemStatus is the result of scanning engine output for a
// report. Malformed means a line attempted the report grammar but did not
// decode, so callers must settle it as a plain failure.
type EnvironmentProblemStatus uint8

const (
	NoEnvironmentProblem EnvironmentProblemStatus = iota
	EnvironmentProblemFound
	EnvironmentProblemMalformed
)

func environmentProblemAttempt(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, coreexecutor.EnvironmentProblemCode+"/") ||
		trimmed == coreexecutor.EnvironmentProblemCode
}

// DecodeEnvironmentProblem scans completed engine output for an environment
// problem report. The first well-formed report wins; if no report is valid but
// a line attempted the grammar, Malformed is returned.
func DecodeEnvironmentProblem(outputs ...string) (coreexecutor.EnvironmentProblem, EnvironmentProblemStatus) {
	malformed := false
	for _, output := range outputs {
		for line := range strings.SplitSeq(output, "\n") {
			if !environmentProblemAttempt(line) {
				continue
			}
			p, ok := coreexecutor.EnvironmentProblemFromReason(strings.TrimSpace(line))
			if !ok {
				malformed = true
				continue
			}
			p.Detail = redactEnvironmentProblemDetail(p.Detail)
			if !p.Valid() {
				malformed = true
				continue
			}
			return p, EnvironmentProblemFound
		}
	}
	if malformed {
		return coreexecutor.EnvironmentProblem{}, EnvironmentProblemMalformed
	}
	return coreexecutor.EnvironmentProblem{}, NoEnvironmentProblem
}

func redactEnvironmentProblemDetail(detail string) string {
	matcher, err := redaction.Environment(os.Environ())
	if err != nil {
		return redaction.DiagnosticUnavailable
	}
	redacted := matcher.ReplaceWithPolicy(detail)
	if strings.TrimSpace(redacted) == "" {
		return "unavailable"
	}
	if len(redacted) > coreexecutor.EnvironmentProblemDetailLimit {
		cut := coreexecutor.EnvironmentProblemDetailLimit
		for cut > 0 && !utf8.RuneStart(redacted[cut]) {
			cut--
		}
		redacted = redacted[:cut]
	}
	redacted = strings.TrimSpace(redacted)
	if redacted == "" {
		return "unavailable"
	}
	return redacted
}

// SanitizeEnvironmentProblemLine redacts a line that attempts the report
// grammar while preserving the report prefix and kind so adapters can still
// decode it. Non-report lines pass through unchanged.
func SanitizeEnvironmentProblemLine(line string) string {
	if !environmentProblemAttempt(line) {
		return line
	}
	trimmed := strings.TrimSpace(line)
	if p, ok := coreexecutor.EnvironmentProblemFromReason(trimmed); ok {
		p.Detail = redactEnvironmentProblemDetail(p.Detail)
		if !p.Valid() {
			return redaction.DiagnosticUnavailable
		}
		return p.FailureReason()
	}
	matcher, err := redaction.Environment(os.Environ())
	if err != nil {
		return redaction.DiagnosticUnavailable
	}
	return matcher.ReplaceWithPolicy(line)
}

// SanitizeEnvironmentProblemText redacts report attempts across a complete
// drained stream while keeping line structure intact.
func SanitizeEnvironmentProblemText(text string) string {
	if !strings.Contains(text, coreexecutor.EnvironmentProblemCode) {
		return text
	}
	var out strings.Builder
	for len(text) > 0 {
		line, rest, found := strings.Cut(text, "\n")
		carriage := strings.HasSuffix(line, "\r")
		if carriage {
			line = strings.TrimSuffix(line, "\r")
		}
		out.WriteString(SanitizeEnvironmentProblemLine(line))
		if carriage {
			out.WriteByte('\r')
		}
		if found {
			out.WriteByte('\n')
			text = rest
			continue
		}
		break
	}
	return out.String()
}

// EnvironmentProblemFailedEvent constructs the typed adapter failure for a
// validated report.
func EnvironmentProblemFailedEvent(taskID string, p coreexecutor.EnvironmentProblem) iexecutor.FailedEvent {
	return iexecutor.FailedEvent{
		Action:       iexecutor.ActionFailed,
		TaskID:       taskID,
		Reason:       p.FailureReason(),
		AttemptCount: 1,
		Err:          &coreexecutor.EnvironmentProblemError{Problem: p},
	}
}

// MalformedEnvironmentProblemFailedEvent is a plain failure with no typed
// environment-problem error, so a malformed report never becomes a report.
func MalformedEnvironmentProblemFailedEvent(taskID string) iexecutor.FailedEvent {
	return iexecutor.FailedEvent{
		Action:       iexecutor.ActionFailed,
		TaskID:       taskID,
		Reason:       "invalid environment report",
		AttemptCount: 1,
	}
}

// environmentReportWriter forwards ordinary output immediately while holding
// only a line whose prefix might be an environment report. Leading whitespace
// before the report code is buffered with the prefix, and an attempt is held
// through its newline and redacted before reaching both live and retained
// downstream writers.
type environmentReportWriter struct {
	dst      io.Writer
	pending  []byte
	mode     reportLineMode
	marker   int
	writeErr error
}

type reportLineMode uint8

const (
	reportLineStart reportLineMode = iota
	reportLinePassthrough
	reportLineAttempt
)

var environmentProblemMarker = []byte(coreexecutor.EnvironmentProblemCode)

func newEnvironmentReportWriter(dst io.Writer) *environmentReportWriter {
	if dst == nil {
		dst = io.Discard
	}
	return &environmentReportWriter{dst: dst}
}

func (w *environmentReportWriter) Write(p []byte) (int, error) {
	total := len(p)
	if w.writeErr != nil {
		return 0, w.writeErr
	}
	for len(p) > 0 {
		switch w.mode {
		case reportLinePassthrough:
			index := bytes.IndexByte(p, '\n')
			if index < 0 {
				if err := w.write(p); err != nil {
					return total - len(p), err
				}
				return total, nil
			}
			if err := w.write(p[:index+1]); err != nil {
				return total - len(p), err
			}
			p = p[index+1:]
			w.mode = reportLineStart

		case reportLineAttempt:
			index := bytes.IndexByte(p, '\n')
			if index < 0 {
				w.pending = append(w.pending, p...)
				return total, nil
			}
			w.pending = append(w.pending, p[:index]...)
			line := string(w.pending)
			w.pending = w.pending[:0]
			sanitized := SanitizeEnvironmentProblemLine(line)
			if err := w.write([]byte(sanitized)); err != nil {
				return total - len(p), err
			}
			if err := w.write([]byte{'\n'}); err != nil {
				return total - len(p), err
			}
			p = p[index+1:]
			w.mode = reportLineStart
			w.marker = 0

		case reportLineStart:
			if w.marker == 0 {
				// Consume leading whitespace (including multi-byte runes) before
				// deciding whether the line begins with the report code.
				i := 0
				var first rune
				var firstSize int
				needMore := false
				for i < len(w.pending) {
					if !utf8.FullRune(w.pending[i:]) {
						needMore = true
						break
					}
					r, size := utf8.DecodeRune(w.pending[i:])
					if unicode.IsSpace(r) {
						i += size
						continue
					}
					first, firstSize = r, size
					break
				}
				if needMore {
					w.pending = append(w.pending, p[0])
					p = p[1:]
					continue
				}
				if i < len(w.pending) {
					if first == rune(environmentProblemMarker[0]) && firstSize == 1 {
						w.marker = 1
						continue
					}
					var err error
					p, err = w.streamOrdinary(p)
					if err != nil {
						return total - len(p), err
					}
					continue
				}
				w.pending = append(w.pending, p[0])
				p = p[1:]
				continue
			}
			// The non-whitespace prefix matched part of the report code.
			if w.marker < len(environmentProblemMarker) {
				b := p[0]
				if b == environmentProblemMarker[w.marker] {
					w.pending = append(w.pending, b)
					p = p[1:]
					w.marker++
					continue
				}
				w.marker = 0
				var err error
				p, err = w.streamOrdinary(p)
				if err != nil {
					return total - len(p), err
				}
				continue
			}
			// Full code matched; inspect the next byte.
			b := p[0]
			if b == '/' {
				w.pending = append(w.pending, b)
				p = p[1:]
				w.mode = reportLineAttempt
				continue
			}
			if b == '\n' {
				if err := w.write([]byte(SanitizeEnvironmentProblemLine(string(w.pending)))); err != nil {
					return total - len(p), err
				}
				if err := w.write([]byte{'\n'}); err != nil {
					return total - len(p), err
				}
				w.pending = w.pending[:0]
				w.marker = 0
				p = p[1:]
				continue
			}
			if b == '\r' {
				w.pending = append(w.pending, b)
				p = p[1:]
				w.mode = reportLineAttempt
				continue
			}
			// Code followed by another character is ordinary prose.
			w.marker = 0
			var err error
			p, err = w.streamOrdinary(p)
			if err != nil {
				return total - len(p), err
			}
		}
	}
	return total, nil
}

// streamOrdinary releases the current ordinary line prefix together with the
// rest of the line from p in one write, preserving the caller's write boundary
// for capture consumers. It returns the unconsumed suffix after a newline.
func (w *environmentReportWriter) streamOrdinary(p []byte) ([]byte, error) {
	index := bytes.IndexByte(p, '\n')
	end := len(p)
	if index >= 0 {
		end = index + 1
	}
	if len(w.pending) > 0 {
		chunk := make([]byte, 0, len(w.pending)+end)
		chunk = append(chunk, w.pending...)
		chunk = append(chunk, p[:end]...)
		w.pending = w.pending[:0]
		if err := w.write(chunk); err != nil {
			return p, err
		}
	} else if err := w.write(p[:end]); err != nil {
		return p, err
	}
	if index < 0 {
		w.mode = reportLinePassthrough
		return p[len(p):], nil
	}
	w.mode = reportLineStart
	return p[index+1:], nil
}

func (w *environmentReportWriter) write(p []byte) error {
	if len(p) == 0 {
		return nil
	}
	_, err := w.dst.Write(p)
	if err != nil {
		w.writeErr = err
	}
	return err
}

func (w *environmentReportWriter) Flush() error {
	if w.writeErr != nil {
		return w.writeErr
	}
	var text []byte
	switch w.mode {
	case reportLineAttempt:
		text = []byte(SanitizeEnvironmentProblemLine(string(w.pending)))
	case reportLineStart, reportLinePassthrough:
		text = append([]byte(nil), w.pending...)
	}
	w.pending = w.pending[:0]
	if len(text) > 0 {
		if err := w.write(text); err != nil {
			return err
		}
	}
	w.mode = reportLineStart
	w.marker = 0
	return nil
}

type reportStdoutCloser struct {
	inner   io.Writer
	writers []*environmentReportWriter
}

func (w *reportStdoutCloser) Write(p []byte) (int, error) { return w.inner.Write(p) }

func (w *reportStdoutCloser) Close() error {
	var errs []error
	if closer, ok := w.inner.(io.Closer); ok {
		errs = append(errs, closer.Close())
	}
	for _, writer := range w.writers {
		if writer != nil {
			errs = append(errs, writer.Flush())
		}
	}
	return errors.Join(errs...)
}

type stderrReportFilter struct {
	inner io.WriteCloser
	lines *environmentReportWriter
}

func (w *stderrReportFilter) Write(p []byte) (int, error) { return w.inner.Write(p) }

func (w *stderrReportFilter) Close() error {
	var errs []error
	if w.inner != nil {
		errs = append(errs, w.inner.Close())
	}
	if w.lines != nil {
		errs = append(errs, w.lines.Flush())
	}
	return errors.Join(errs...)
}

type writerCloser struct{ io.Writer }

func (writerCloser) Close() error { return nil }

// wrapOutput installs the environment-report redaction at both live and
// retained output boundaries while preserving any adapter-specific transform.
func wrapStdoutTransform(transform func(capture, tee io.Writer) io.Writer) func(capture, tee io.Writer) io.Writer {
	return func(capture, tee io.Writer) io.Writer {
		captureLines := newEnvironmentReportWriter(capture)
		var teeLines *environmentReportWriter
		var teeWriter io.Writer
		if tee != nil {
			teeLines = newEnvironmentReportWriter(tee)
			teeWriter = teeLines
		}
		var inner io.Writer
		if transform != nil {
			inner = transform(captureLines, teeWriter)
		}
		if inner == nil {
			if teeWriter != nil {
				inner = io.MultiWriter(captureLines, teeWriter)
			} else {
				inner = captureLines
			}
		}
		return &reportStdoutCloser{inner: inner, writers: []*environmentReportWriter{captureLines, teeLines}}
	}
}

func wrapStderrFilter(filter func(io.Writer) io.WriteCloser) func(io.Writer) io.WriteCloser {
	return func(dst io.Writer) io.WriteCloser {
		lines := newEnvironmentReportWriter(dst)
		var inner io.WriteCloser = writerCloser{lines}
		if filter != nil {
			inner = filter(lines)
		}
		return &stderrReportFilter{inner: inner, lines: lines}
	}
}
