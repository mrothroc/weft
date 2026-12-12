package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"sync"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// timingEnv names the environment variable make check's `test` target sets to
// ask this shim to capture per-package timings. It is unset before the child Go
// command runs so a nested invocation cannot capture a second time.
const timingEnv = "WEFT_PACKAGE_TIMING_OUT"

// runGoCommand is the Go command invocation the shim captures. It is a package
// variable so tests can drive the capture with a fake producer instead of a
// real Go toolchain.
var runGoCommand = cliartifact.RunGoCommand

// openTimingFile opens the shim's timing ledger. O_APPEND is required: the
// parallel and serial legs both run through this shim with
// WEFT_PACKAGE_TIMING_OUT set, and a truncating open would erase the first
// leg's records. The `test` recipe deletes the file once before both legs, so
// append (not truncate) is what preserves freshness per run.
func openTimingFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}

// runCaptured runs the Go command unchanged, streams its output to stdout, and
// appends one JSON line per package-level pass/fail outcome (with its Elapsed)
// to outPath for check-package-budgets to read. The Go command's own arguments
// are passed through untouched: injecting `-json` would run the test binaries
// in test2json verbose mode, changing output volume and timing for
// short-deadline tests. The package walls come from the ordinary `ok`/`FAIL`
// summary lines instead.
//
// Appending is required because both the parallel and serial legs run through
// this shim; the `test` recipe deletes the file once before the legs, so each
// run still starts fresh. It returns the child's exit status.
func runCaptured(outPath string, args []string) int {
	return runCapturedTo(outPath, args, os.Stdout)
}

// runCapturedTo is runCaptured with an explicit human-output destination, so a
// test can make the renderer slow without touching os.Stdout.
func runCapturedTo(outPath string, args []string, out io.Writer) int {
	if dir := filepath.Dir(outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	timing, err := openTimingFile(outPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	defer timing.Close()

	r, w, err := os.Pipe()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	saved := os.Stdout
	os.Stdout = w
	// A dedicated drainer moves the Go command's output into an unbounded
	// in-memory spool as fast as the kernel delivers it. The renderer reads the
	// spool, so a slow terminal or capture parser can never fill the pipe and
	// stall the test run.
	sp := newSpool()
	drained := make(chan struct{})
	go func() {
		_, _ = io.Copy(sp, r)
		_ = sp.Close()
		close(drained)
	}()
	done := make(chan int, 1)
	go func() {
		code := runGoCommand(args)
		_ = w.Close()
		done <- code
	}()

	streamErr := streamTimings(sp, timing, out)
	<-drained
	_ = r.Close()
	code := <-done
	os.Stdout = saved
	if streamErr != nil {
		fmt.Fprintln(os.Stderr, streamErr)
		return 2
	}
	return code
}

// spool is an unbounded in-memory pipe. Write never blocks on a reader: it
// appends to memory and returns. Read blocks until data is available or the
// spool is closed. This is what keeps the Go command off the renderer's
// progress.
type spool struct {
	mu     sync.Mutex
	cond   *sync.Cond
	buf    bytes.Buffer
	closed bool
}

func newSpool() *spool {
	s := &spool{}
	s.cond = sync.NewCond(&s.mu)
	return s
}

func (s *spool) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return 0, io.ErrClosedPipe
	}
	n, err := s.buf.Write(p)
	s.cond.Broadcast()
	return n, err
}

func (s *spool) Read(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for s.buf.Len() == 0 && !s.closed {
		s.cond.Wait()
	}
	if s.buf.Len() == 0 {
		return 0, io.EOF
	}
	return s.buf.Read(p)
}

func (s *spool) Close() error {
	s.mu.Lock()
	s.closed = true
	s.cond.Broadcast()
	s.mu.Unlock()
	return nil
}

// packageTiming is one recorded package-level terminal outcome. The ledger
// check-package-budgets reads is a JSON-lines file of these records.
type packageTiming struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Elapsed float64 `json:"Elapsed"`
}

// packageLineRe matches the ordinary `go test` package summary lines:
//
//	ok  	wefthq.dev/weft/a/b	1.25s
//	FAIL	wefthq.dev/weft/a/c	600.75s
//
// A build failure (`FAIL pkg [build failed]`) carries no elapsed and does not
// match. A `?` line (no test files) does not match either and is not recorded.
var packageLineRe = regexp.MustCompile(`^(ok|FAIL)\s+(\S+)\s+([0-9]+(?:\.[0-9]+)?)s(?:\s|$)`)

// packageTimingFromLine returns the package outcome encoded by a summary line,
// if the line is one.
func packageTimingFromLine(line []byte) (packageTiming, bool) {
	m := packageLineRe.FindSubmatch(line)
	if m == nil {
		return packageTiming{}, false
	}
	elapsed, err := strconv.ParseFloat(string(m[3]), 64)
	if err != nil {
		return packageTiming{}, false
	}
	action := "fail"
	if string(m[1]) == "ok" {
		action = "pass"
	}
	return packageTiming{Action: action, Package: string(m[2]), Elapsed: elapsed}, true
}

// streamTimings reads ordinary `go test` output from r, re-emits every line to
// out so the run reads like a normal `go test`, and writes one JSON line per
// package summary line to timing. Lines that are not package summaries are
// passed through unchanged and are not recorded.
func streamTimings(r io.Reader, timing, out io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if _, err := out.Write(line); err != nil {
			return err
		}
		if _, err := out.Write([]byte{'\n'}); err != nil {
			return err
		}
		ev, ok := packageTimingFromLine(line)
		if !ok {
			continue
		}
		record, err := json.Marshal(ev)
		if err != nil {
			return err
		}
		// One Write of one complete line. With O_APPEND a single regular-file
		// write is atomic, so concurrent shim invocations cannot interleave a
		// partial line even though they share the file.
		record = append(record, '\n')
		if _, err := timing.Write(record); err != nil {
			return err
		}
	}
	return scanner.Err()
}
