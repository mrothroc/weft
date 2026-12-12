package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// captureArgs runs runCapturedTo with a fake Go command and returns the argv the
// shim passed to the command. It also returns the captured timing file contents.
func captureArgs(t *testing.T, args []string) ([]string, string) {
	t.Helper()
	oldRun := runGoCommand
	defer func() { runGoCommand = oldRun }()
	var got []string
	runGoCommand = func(argv []string) int {
		got = append([]string(nil), argv...)
		return 0
	}
	path := filepath.Join(t.TempDir(), "test-package-budgets.jsonl")
	// A discarding destination keeps the shim from writing to the test's stdout.
	out := filepath.Join(t.TempDir(), "human.out")
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if code := runCapturedTo(path, args, f); code != 0 {
		t.Fatalf("runCapturedTo = %d, want 0", code)
	}
	raw, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return got, string(raw)
}

// TestCapturePassesArgsUnchanged pins H2: the capture must not inject `-json`
// into go test. `go test -json` runs the test binary in test2json verbose mode,
// changing output volume and timing for short-deadline tests; the capture reads
// package walls off ordinary output lines instead.
func TestCapturePassesArgsUnchanged(t *testing.T) {
	in := []string{"test", "-count=1", "-timeout=10m", "wefthq.dev/weft/pkg"}
	got, _ := captureArgs(t, in)
	if len(got) != len(in) {
		t.Fatalf("capture changed go test argv: got %v, want %v", got, in)
	}
	for i := range in {
		if got[i] != in[i] {
			t.Fatalf("capture changed go test argv: got %v, want %v", got, in)
		}
	}
}

// slowWriter models a renderer that cannot keep up with the Go command's
// output. It sleeps on every write.
type slowWriter struct {
	delay time.Duration
	bytes atomic.Int64
}

func (s *slowWriter) Write(p []byte) (int, error) {
	time.Sleep(s.delay)
	s.bytes.Add(int64(len(p)))
	return len(p), nil
}

// TestCaptureDoesNotBlockProducerOnSlowConsumer is the H1 guarantee: a slow
// renderer downstream of the capture must not fill the pipe and stall the Go
// command. The producer reports how long its writes took; the consumer sleeps
// long enough that a synchronous reader would leave the producer blocked.
func TestCaptureDoesNotBlockProducerOnSlowConsumer(t *testing.T) {
	oldRun := runGoCommand
	defer func() { runGoCommand = oldRun }()

	const total = 2 << 20 // 2 MiB
	const lineSize = 4 << 10
	var producer time.Duration
	runGoCommand = func(args []string) int {
		line := append(bytes.Repeat([]byte("x"), lineSize), '\n')
		start := time.Now()
		for written := 0; written < total; written += len(line) {
			if _, err := os.Stdout.Write(line); err != nil {
				break
			}
		}
		producer = time.Since(start)
		return 0
	}

	slow := &slowWriter{delay: 2 * time.Millisecond}
	path := filepath.Join(t.TempDir(), "test-package-budgets.jsonl")
	if code := runCapturedTo(path, []string{"test", "./pkg"}, slow); code != 0 {
		t.Fatalf("runCapturedTo = %d, want 0", code)
	}
	if producer > 500*time.Millisecond {
		t.Fatalf("slow consumer stalled the producer: producer wrote %d bytes in %v", total, producer)
	}
	if slow.bytes.Load() == 0 {
		t.Fatal("slow consumer saw no output; the producer did not run")
	}
}

// TestStreamTimingsRecordsPlainOutcomes proves the capture reads pass, fail and
// timeout package lines off ordinary `go test` output and records one JSON line
// per package. A timeout is a FAIL with its elapsed wall.
func TestStreamTimingsRecordsPlainOutcomes(t *testing.T) {
	stream := strings.Join([]string{
		"=== RUN   TestX",
		"--- PASS: TestX (0.01s)",
		"PASS",
		"ok  \twefthq.dev/weft/a/b\t1.25s",
		"--- FAIL: TestY (0.02s)",
		"FAIL",
		"FAIL\twefthq.dev/weft/a/c\t600.75s",
		"FAIL",
		"panic: test timed out after 10m0s",
	}, "\n") + "\n"

	var timing, out bytes.Buffer
	if err := streamTimings(strings.NewReader(stream), &timing, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "=== RUN   TestX") {
		t.Fatalf("output text was not rendered: %q", out.String())
	}
	if !strings.Contains(out.String(), "ok  \twefthq.dev/weft/a/b\t1.25s") {
		t.Fatalf("package ok line was not rendered: %q", out.String())
	}

	type record struct {
		Action  string  `json:"Action"`
		Package string  `json:"Package"`
		Elapsed float64 `json:"Elapsed"`
	}
	got := map[string]record{}
	for _, line := range strings.Split(strings.TrimSpace(timing.String()), "\n") {
		var ev record
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("record %q is not JSON: %v", line, err)
		}
		got[ev.Package] = ev
	}
	if ev, ok := got["wefthq.dev/weft/a/b"]; !ok || ev.Action != "pass" || ev.Elapsed != 1.25 {
		t.Fatalf("pass record wrong: %+v", got)
	}
	if ev, ok := got["wefthq.dev/weft/a/c"]; !ok || ev.Action != "fail" || ev.Elapsed != 600.75 {
		t.Fatalf("fail/timeout record wrong: %+v", got)
	}
	if len(got) != 2 {
		t.Fatalf("recorded %d packages, want 2: %q", len(got), timing.String())
	}
}

// TestTimingFileAppendsAcrossInvocations reproduces the two-leg make check: the
// shim opens the timing file once per leg. The second leg must append to the
// first leg's records, not truncate them.
func TestTimingFileAppendsAcrossInvocations(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test-package-budgets.jsonl")
	for _, pkg := range []string{"internal/cli", "test/e2e/cli"} {
		f, err := openTimingFile(path)
		if err != nil {
			t.Fatal(err)
		}
		stream := "ok  \twefthq.dev/weft/" + pkg + "\t1.25s\n"
		if err := streamTimings(strings.NewReader(stream), f, io.Discard); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range []string{"internal/cli", "test/e2e/cli"} {
		if !strings.Contains(string(raw), pkg) {
			t.Fatalf("timing file lost %q:\n%s", pkg, raw)
		}
	}
}

// TestConcurrentTimingWritersDoNotInterleave proves each record is one complete
// line even when two shim invocations append at once. O_APPEND makes a single
// write atomic for a regular file, so the writer must not split a line.
func TestConcurrentTimingWritersDoNotInterleave(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test-package-budgets.jsonl")
	f, err := openTimingFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	const writers, lines = 2, 200
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < lines; i++ {
				stream := "ok  \twefthq.dev/weft/pkg/" + string(rune('a'+w)) + "\t1.0s\n"
				if err := streamTimings(strings.NewReader(stream), f, io.Discard); err != nil {
					t.Errorf("writer %d: %v", w, err)
					return
				}
			}
		}(w)
	}
	wg.Wait()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var ev struct {
			Action  string  `json:"Action"`
			Package string  `json:"Package"`
			Elapsed float64 `json:"Elapsed"`
		}
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			t.Fatalf("interleaved or truncated record %q: %v", line, err)
		}
		seen++
	}
	if seen != writers*lines {
		t.Fatalf("recorded %d lines, want %d", seen, writers*lines)
	}
}

// timingRecord is one decoded ledger line. Elapsed is a pointer so a record
// that carries no wall measurement is distinguishable from one that measured
// 0 s, and Cached/Reason cover the non-wall summary forms.
type timingRecord struct {
	Action  string   `json:"Action"`
	Package string   `json:"Package"`
	Elapsed *float64 `json:"Elapsed"`
	Cached  bool     `json:"Cached"`
	Reason  string   `json:"Reason"`
}

func decodeTiming(t *testing.T, raw string) []timingRecord {
	t.Helper()
	var records []timingRecord
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		if line == "" {
			continue
		}
		var rec timingRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("record %q is not JSON: %v", line, err)
		}
		records = append(records, rec)
	}
	return records
}

// streamRecords runs one `go test` output stream through the capture and
// returns the decoded timing records plus the rendered human output.
func streamRecords(t *testing.T, stream string) ([]timingRecord, string) {
	t.Helper()
	var timing, out bytes.Buffer
	if err := streamTimings(strings.NewReader(stream), &timing, &out); err != nil {
		t.Fatal(err)
	}
	return decodeTiming(t, timing.String()), out.String()
}

// TestPackageTimingOKWall covers the ordinary `ok  \tpkg\t1.234s` summary.
func TestPackageTimingOKWall(t *testing.T) {
	records, _ := streamRecords(t, "ok  \texample.com/m/pkg\t1.234s\n")
	if len(records) != 1 {
		t.Fatalf("recorded %d records, want 1: %+v", len(records), records)
	}
	rec := records[0]
	if rec.Action != "pass" || rec.Package != "example.com/m/pkg" || rec.Elapsed == nil || *rec.Elapsed != 1.234 {
		t.Fatalf("ok wall record wrong: %+v", rec)
	}
}

// TestPackageTimingOKCached covers `ok  \tpkg\t(cached)`: a pass with no wall
// measurement, never a 0 s wall.
func TestPackageTimingOKCached(t *testing.T) {
	records, _ := streamRecords(t, "ok  \texample.com/m/pkg\t(cached)\n")
	if len(records) != 1 {
		t.Fatalf("recorded %d records, want 1: %+v", len(records), records)
	}
	rec := records[0]
	if rec.Action != "pass" || rec.Package != "example.com/m/pkg" || !rec.Cached || rec.Elapsed != nil {
		t.Fatalf("cached record wrong: %+v", rec)
	}
}

// TestPackageTimingOKNoTestsToRun covers the `[no tests to run]` suffix.
func TestPackageTimingOKNoTestsToRun(t *testing.T) {
	records, _ := streamRecords(t, "ok  \texample.com/m/pkg\t1.2s [no tests to run]\n")
	if len(records) != 1 {
		t.Fatalf("recorded %d records, want 1: %+v", len(records), records)
	}
	rec := records[0]
	if rec.Action != "pass" || rec.Elapsed == nil || *rec.Elapsed != 1.2 {
		t.Fatalf("no-tests-to-run record wrong: %+v", rec)
	}
}

// TestPackageTimingOKCoverage covers the coverage suffix, alone and combined
// with `[no tests to run]`; the suffix is ignored and the wall is recorded.
func TestPackageTimingOKCoverage(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stream string
	}{
		{"coverage-only", "ok  \texample.com/m/pkg\t1.2s\tcoverage: 80.0% of statements\n"},
		{"coverage-and-no-tests", "ok  \texample.com/m/pkg\t1.3s\tcoverage: 0.0% of statements [no tests to run]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records, _ := streamRecords(t, tc.stream)
			if len(records) != 1 {
				t.Fatalf("recorded %d records, want 1: %+v", len(records), records)
			}
			rec := records[0]
			if rec.Action != "pass" || rec.Package != "example.com/m/pkg" || rec.Elapsed == nil {
				t.Fatalf("coverage record wrong: %+v", rec)
			}
		})
	}
}

// TestPackageTimingNoTestFiles covers `?   \tpkg\t[no test files]`: recorded as
// the distinct "notest" action, so the checker can make a budgeted package in
// this state a ledger error instead of a skip.
func TestPackageTimingNoTestFiles(t *testing.T) {
	records, _ := streamRecords(t, "?   \texample.com/m/pkg\t[no test files]\n")
	if len(records) != 1 {
		t.Fatalf("recorded %d records, want 1: %+v", len(records), records)
	}
	rec := records[0]
	if rec.Action != "notest" || rec.Package != "example.com/m/pkg" || rec.Elapsed != nil {
		t.Fatalf("no-test-files record wrong: %+v", rec)
	}
}

// TestPackageTimingBuildFailed covers `FAIL\tpkg [build failed]`: a fail with no
// wall measurement and a reason.
func TestPackageTimingBuildFailed(t *testing.T) {
	records, _ := streamRecords(t, "FAIL\texample.com/m/pkg [build failed]\n")
	if len(records) != 1 {
		t.Fatalf("recorded %d records, want 1: %+v", len(records), records)
	}
	rec := records[0]
	if rec.Action != "fail" || rec.Package != "example.com/m/pkg" || rec.Elapsed != nil || rec.Reason != "build failed" {
		t.Fatalf("build-failed record wrong: %+v", rec)
	}
}

// TestPackageTimingSetupFailed covers `FAIL\tpkg [setup failed]`.
func TestPackageTimingSetupFailed(t *testing.T) {
	records, _ := streamRecords(t, "FAIL\texample.com/m/pkg [setup failed]\n")
	if len(records) != 1 {
		t.Fatalf("recorded %d records, want 1: %+v", len(records), records)
	}
	rec := records[0]
	if rec.Action != "fail" || rec.Elapsed != nil || rec.Reason != "setup failed" {
		t.Fatalf("setup-failed record wrong: %+v", rec)
	}
}

// TestPackageTimingTimeoutWithWall covers a timeout's `FAIL\tpkg\t600.714s`:
// a fail with its wall. The preceding panic line produces no record.
func TestPackageTimingTimeoutWithWall(t *testing.T) {
	stream := "panic: test timed out after 10m0s\n" +
		"FAIL\texample.com/m/pkg\t600.714s\nFAIL\n"
	records, _ := streamRecords(t, stream)
	if len(records) != 1 {
		t.Fatalf("recorded %d records, want 1: %+v", len(records), records)
	}
	rec := records[0]
	if rec.Action != "fail" || rec.Elapsed == nil || *rec.Elapsed != 600.714 {
		t.Fatalf("timeout record wrong: %+v", rec)
	}
}

// TestPackageTimingTimeoutTruncatedNoRecord pins that a panic line without the
// wall line produces no shim record; the checker's requested-set accounting is
// what turns that into a fail by name.
func TestPackageTimingTimeoutTruncatedNoRecord(t *testing.T) {
	records, _ := streamRecords(t, "panic: test timed out after 10m0s\n")
	if len(records) != 0 {
		t.Fatalf("truncated panic produced records: %+v", records)
	}
}

// TestPackageTimingNonSummariesIgnored proves lines that merely resemble a
// summary (indented test output, `--- FAIL:`, bare PASS/FAIL) are passed
// through but not recorded.
func TestPackageTimingNonSummariesIgnored(t *testing.T) {
	stream := strings.Join([]string{
		"    ok  \texample.com/m/indented\t1s",
		"--- FAIL: TestX (0.00s)",
		"PASS",
		"FAIL",
		"=== RUN   TestX",
		"# example.com/m/bad",
	}, "\n") + "\n"
	records, out := streamRecords(t, stream)
	if len(records) != 0 {
		t.Fatalf("non-summaries produced records: %+v", records)
	}
	if !strings.Contains(out, "    ok  \texample.com/m/indented\t1s") {
		t.Fatalf("non-summary output was not rendered: %q", out)
	}
}

// TestCaptureRecordsRequestedPackages proves the shim writes one requested
// marker per explicit package operand before the Go command runs.
func TestCaptureRecordsRequestedPackages(t *testing.T) {
	oldRun := runGoCommand
	defer func() { runGoCommand = oldRun }()
	runGoCommand = func([]string) int { return 0 }

	path := filepath.Join(t.TempDir(), "test-package-budgets.jsonl")
	args := []string{"test", "-count=1", "-timeout=10m", "example.com/m/a", "example.com/m/b"}
	if code := runCapturedTo(path, args, io.Discard); code != 0 {
		t.Fatalf("runCapturedTo = %d, want 0", code)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, rec := range decodeTiming(t, string(raw)) {
		if rec.Action == "requested" {
			seen[rec.Package] = true
		}
	}
	for _, pkg := range []string{"example.com/m/a", "example.com/m/b"} {
		if !seen[pkg] {
			t.Fatalf("missing requested marker for %s: %s", pkg, raw)
		}
	}
}

// TestCaptureRefusesPackagePatterns documents the explicit-list requirement:
// the capture path always receives a resolved package list, so a pattern is
// refused before any Go command runs rather than silently producing no
// requested set.
func TestCaptureRefusesPackagePatterns(t *testing.T) {
	oldRun := runGoCommand
	defer func() { runGoCommand = oldRun }()
	ran := false
	runGoCommand = func([]string) int { ran = true; return 0 }

	path := filepath.Join(t.TempDir(), "test-package-budgets.jsonl")
	if code := runCapturedTo(path, []string{"test", "./..."}, io.Discard); code != 2 {
		t.Fatalf("pattern operand: exit=%d, want 2", code)
	}
	if ran {
		t.Fatal("ran the Go command despite a package pattern")
	}
}
