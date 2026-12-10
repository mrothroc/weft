package logsink

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"wefthq.dev/weft/internal/redaction"
)

// CrashSuffix is appended to a worker log path to name its crash file. It is
// spelled here once: the writer (the capture collector) and
// every reader go through CrashPath, so the two can never drift.
const CrashSuffix = ".crash"

// CrashSectionHeader labels the crash-dump section a reader appends after the
// ordinary tail. New captures are sanitized in the collector before persistence.
const CrashSectionHeader = redaction.CrashSectionHeading

// CrashPath returns the crash file sibling to the worker log at logPath.
func CrashPath(logPath string) string { return logPath + CrashSuffix }

// headReadLineMax bounds a single line the forward crash read will accept. A
// goroutine dump line is short; this is generous headroom rather than a real
// limit.
const headReadLineMax = 1 << 20 // 1 MiB

// TailCrash returns the FIRST n lines of the crash file sibling to logPath,
// with read-time defense in depth. New collectors sanitize runtime bytes before
// writing this file. Legacy crash files may contain raw runtime output; their
// generation admission belongs to the worker-logs reader.
//
// The HEAD is read on purpose, not the tail: the runtime prints the signal or
// panic line and the offending goroutine first, then a few hundred idle runtime
// goroutines. A last-n window would return nothing but scheduler noise and drop
// the one line that explains the crash. n still bounds the section the same way
// it bounds the log tail.
//
// found is false when the worker has no crash file, which is the ordinary case
// (a worker that never crashed) and is not an error. A missing file, an empty
// file all read as absent.
func TailCrash(logPath string, n int) (section []byte, found bool, err error) {
	r := DefaultRedactor(os.Environ())
	if err := r.AdmissionError(); err != nil {
		return nil, false, err
	}
	if n <= 0 {
		n = 1
	}
	f, offset, _, err := readCaptureFile(CrashPath(logPath), "crash", false)
	if os.IsNotExist(err) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	if _, err = f.Seek(offset, 0); err != nil {
		return nil, false, err
	}
	lines, err := headOpenedLines(f, n)
	found = len(lines) > 0
	if err != nil {
		return nil, false, fmt.Errorf("logsink: read crash file for %s: %w", logPath, err)
	}
	if !found || len(lines) == 0 {
		return nil, false, nil
	}
	// One redactor across all the lines: it is stateful for multi-line PEM
	// blocks, so a key split over several lines must be masked as one block.
	out := make([][]byte, 0, len(lines))
	for _, line := range lines {
		out = append(out, []byte(r.Redact(string(line))))
	}
	return bytes.Join(out, nil), true, nil
}

func headOpenedLines(f *os.File, n int) ([][]byte, error) {
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64<<10), headReadLineMax)
	out := make([][]byte, 0, n)
	for sc.Scan() {
		line := make([]byte, 0, len(sc.Bytes())+1)
		line = append(line, sc.Bytes()...)
		line = append(line, '\n')
		out = append(out, line)
		if len(out) >= n {
			break
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("logsink: read crash: %w", err)
	}
	return out, nil
}
