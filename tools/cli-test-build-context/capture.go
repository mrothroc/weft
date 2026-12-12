package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

// timingEnv names the environment variable make check's `test` target sets to
// ask this shim to capture per-package timings. It is unset before the child Go
// command runs so a nested invocation cannot capture a second time.
const timingEnv = "WEFT_PACKAGE_TIMING_OUT"

// openTimingFile opens the shim's timing ledger. O_APPEND is required: the
// parallel and serial legs both run through this shim with
// WEFT_PACKAGE_TIMING_OUT set, and a truncating open would erase the first
// leg's records. The `test` recipe deletes the file once before both legs, so
// append (not truncate) is what preserves freshness per run.
func openTimingFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}

// runCaptured runs the Go command with `-json` inserted into `go test`, streams
// the human-readable output to stdout, and appends one JSON line per
// package-level pass/fail/skip event (with its Elapsed) to outPath for
// check-package-budgets to read. Appending is required because both the
// parallel and serial legs run through this shim; the `test` recipe deletes the
// file once before the legs, so each run still starts fresh. It returns the
// child's exit status.
func runCaptured(outPath string, args []string) int {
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
	done := make(chan int, 1)
	go func() {
		code := cliartifact.RunGoCommand(injectJSON(args))
		_ = w.Close()
		done <- code
	}()

	streamErr := streamTimings(r, timing, saved)
	_ = r.Close()
	code := <-done
	os.Stdout = saved
	if streamErr != nil {
		fmt.Fprintln(os.Stderr, streamErr)
		return 2
	}
	return code
}

// injectJSON inserts `-json` immediately after a `test` subcommand so the
// command emits package-level Elapsed records. Other subcommands are untouched.
func injectJSON(args []string) []string {
	i := 0
	for i < len(args) && (args[i] == "--" || args[i] == "go") {
		i++
	}
	if i >= len(args) || args[i] != "test" {
		return args
	}
	out := make([]string, 0, len(args)+1)
	out = append(out, args[:i+1]...)
	out = append(out, "-json")
	return append(out, args[i+1:]...)
}

// testEvent is the subset of a `go test -json` record this shim forwards.
type testEvent struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Elapsed float64 `json:"Elapsed"`
	Output  string  `json:"Output"`
}

// streamTimings reads Go test JSON from r, re-emits the Output text to out so
// the run reads like a normal `go test`, and writes one JSON line per
// package-level terminal event to timing. A line that is not a JSON test event
// is passed through to out unchanged and is not recorded.
func streamTimings(r io.Reader, timing, out io.Writer) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		var ev testEvent
		if err := json.Unmarshal(line, &ev); err == nil && ev.Package != "" {
			if ev.Output != "" {
				if _, err := io.WriteString(out, ev.Output); err != nil {
					return err
				}
			}
			if ev.Test == "" && (ev.Action == "pass" || ev.Action == "fail" || ev.Action == "skip") {
				record, err := json.Marshal(ev)
				if err != nil {
					return err
				}
				// One Write of one complete line. With O_APPEND a single regular-file
				// write is atomic, so concurrent shim invocations cannot interleave a
				// partial line even though they share the file.
				line := append(record, '\n')
				if _, err := timing.Write(line); err != nil {
					return err
				}
			}
			continue
		}
		if _, err := out.Write(line); err != nil {
			return err
		}
		if _, err := out.Write([]byte{'\n'}); err != nil {
			return err
		}
	}
	return scanner.Err()
}
