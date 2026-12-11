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

// runCaptured runs the Go command with `-json` inserted into `go test`, streams
// the human-readable output to stdout, and truncates outPath before writing the
// package-level pass/fail/skip events (with their Elapsed) for
// check-package-budgets to read. Truncation is intended: there is one
// parallel-leg invocation per test run, so each run starts from a fresh file and
// a stale file from an earlier run can never be read as current. It returns the
// child's exit status.
func runCaptured(outPath string, args []string) int {
	if dir := filepath.Dir(outPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
	}
	timing, err := os.OpenFile(outPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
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
				if _, err := timing.Write(append(record, '\n')); err != nil {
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
