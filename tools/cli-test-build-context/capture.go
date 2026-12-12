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
	"strings"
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
// appends one JSON line per recorded package outcome to outPath for
// check-package-budgets to read. The Go command's own arguments are passed
// through untouched: injecting `-json` would run the test binaries in test2json
// verbose mode, changing output volume and timing for short-deadline tests. The
// package walls come from the ordinary `ok`/`FAIL` summary lines instead.
//
// Before running, one `requested` record is appended per explicit package
// operand, so the checker can tell a package that was asked for but produced no
// wall (a failure) from one that was path-filtered out (a skip).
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
	requested, err := requestedPackages(args)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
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
	if err := writeRequested(timing, requested); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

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

// packageTiming is one recorded package-level outcome. Elapsed is a pointer so
// a record without a wall measurement (cached, build/setup failure, notest)
// never reads as 0 s. Reason carries why a terminal record has no wall; Cached
// marks a cache hit that `-count=1` should prevent.
type packageTiming struct {
	Action  string   `json:"Action"`
	Package string   `json:"Package"`
	Elapsed *float64 `json:"Elapsed,omitempty"`
	Cached  bool     `json:"Cached,omitempty"`
	Reason  string   `json:"Reason,omitempty"`
}

// testOperands returns the package operands of a `go test` invocation, matching
// the Go command's own flag grammar: flags begin with '-', and the value-taking
// flags below may be spelled `-flag value`. `-args`/`--` terminates the Go
// command's own arguments.
func testOperands(args []string) []string {
	i := 0
	for i < len(args) && (args[i] == "--" || args[i] == "go") {
		i++
	}
	if i >= len(args) || args[i] != "test" {
		return nil
	}
	i++
	var operands []string
	for i < len(args) {
		a := args[i]
		if a == "-args" || a == "--" {
			break
		}
		if strings.HasPrefix(a, "-") {
			name := strings.TrimLeft(a, "-")
			hasValue := strings.Contains(name, "=")
			if eq := strings.IndexByte(name, '='); eq >= 0 {
				name = name[:eq]
			}
			if !hasValue && testValueFlags[name] {
				i += 2
			} else {
				i++
			}
			continue
		}
		operands = append(operands, a)
		i++
	}
	return operands
}

// testValueFlags are the `go test` flags that take a separate value. Only they
// consume the next argument when spelled without '='.
var testValueFlags = map[string]bool{
	"run": true, "skip": true, "timeout": true, "coverprofile": true,
	"covermode": true, "coverpkg": true, "blockprofile": true,
	"mutexprofile": true, "cpuprofile": true, "memprofile": true, "trace": true,
	"outputdir": true, "o": true, "exec": true, "toolexec": true, "tags": true,
	"gcflags": true, "ldflags": true, "asmflags": true, "pkgdir": true,
	"overlay": true, "vet": true,
}

// requestedPackages returns the explicit package operands of a `go test`
// invocation. The capture legs always pass a resolved list: the parallel leg
// expands ROOT_TEST_PATTERN with `go list` in test_parallel_packages, and the
// serial e2e runner passes e2e-test's resolved ImportPaths. A pattern would
// make the requested set unknowable, so it is refused rather than recorded as
// absent and silently skipped.
func requestedPackages(args []string) ([]string, error) {
	operands := testOperands(args)
	requested := make([]string, 0, len(operands))
	for _, op := range operands {
		if strings.Contains(op, "...") || strings.Contains(op, "*") {
			return nil, fmt.Errorf("package timing capture requires an explicit package list, not the pattern %q", op)
		}
		requested = append(requested, normalizeOperand(op))
	}
	return requested, nil
}

// normalizeOperand makes a relative directory operand match the import path the
// `go test` summary line reports, which the checker matches by suffix.
func normalizeOperand(op string) string {
	op = strings.TrimPrefix(op, "./")
	if op == "" {
		return "."
	}
	return op
}

// writeRequested records one requested marker per package before the Go command
// runs. Each is one complete line, so an appended marker stays atomic.
func writeRequested(timing io.Writer, packages []string) error {
	for _, pkg := range packages {
		record, err := json.Marshal(packageTiming{Action: "requested", Package: pkg})
		if err != nil {
			return err
		}
		record = append(record, '\n')
		if _, err := timing.Write(record); err != nil {
			return err
		}
	}
	return nil
}

// The summary forms `go test` prints on stdout. Each is anchored at the line
// start: test output that merely resembles a summary (indented, or `--- FAIL:`)
// must not produce a record.
var (
	okWallRe     = regexp.MustCompile(`^ok\s+(\S+)\s+([0-9]+(?:\.[0-9]+)?)s(?:\s|$)`)
	okCachedRe   = regexp.MustCompile(`^ok\s+(\S+)\s+\(cached\)(?:\s|$)`)
	failWallRe   = regexp.MustCompile(`^FAIL\s+(\S+)\s+([0-9]+(?:\.[0-9]+)?)s(?:\s|$)`)
	failReasonRe = regexp.MustCompile(`^FAIL\s+(\S+)\s+\[(build|setup) failed\]\s*$`)
	noTestRe     = regexp.MustCompile(`^\?\s+(\S+)\s+\[no test files\]\s*$`)
)

// packageTimingFromLine returns the package outcome encoded by a summary line,
// if the line is one. Covered forms: `ok pkg 1.234s` (with an optional
// `[no tests to run]` or `coverage:` suffix, ignored), `ok pkg (cached)`,
// `? pkg [no test files]`, `FAIL pkg 600.714s`, and
// `FAIL pkg [build failed]`/`[setup failed]`.
func packageTimingFromLine(line []byte) (packageTiming, bool) {
	if m := okWallRe.FindSubmatch(line); m != nil {
		elapsed, err := strconv.ParseFloat(string(m[2]), 64)
		if err != nil {
			return packageTiming{}, false
		}
		return packageTiming{Action: "pass", Package: string(m[1]), Elapsed: &elapsed}, true
	}
	if m := okCachedRe.FindSubmatch(line); m != nil {
		return packageTiming{Action: "pass", Package: string(m[1]), Cached: true}, true
	}
	if m := failWallRe.FindSubmatch(line); m != nil {
		elapsed, err := strconv.ParseFloat(string(m[2]), 64)
		if err != nil {
			return packageTiming{}, false
		}
		return packageTiming{Action: "fail", Package: string(m[1]), Elapsed: &elapsed}, true
	}
	if m := failReasonRe.FindSubmatch(line); m != nil {
		return packageTiming{Action: "fail", Package: string(m[1]), Reason: string(m[2]) + " failed"}, true
	}
	if m := noTestRe.FindSubmatch(line); m != nil {
		return packageTiming{Action: "notest", Package: string(m[1])}, true
	}
	return packageTiming{}, false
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
