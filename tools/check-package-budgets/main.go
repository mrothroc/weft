// Command check-package-budgets enforces the per-package wall-time budgets in
// test/package-budgets.json against the timings make check recorded.
//
// # Why this gate exists
//
// GO_TEST_TIMEOUT (10m) is a per-package `go test` timeout. A package that
// drifts toward it is invisible until the timeout itself flips the run red,
// and a package that merely grows is invisible entirely. New tests land one at
// a time; each is cheap, and the aggregate creep is nobody's signal. This gate
// turns that creep into a recorded number with a budget and a failing check:
// internal/cli drifted from 431 s to 601 s (a FAIL) against the 600 s timeout
// before anything recorded or flagged it.
//
// # Two budgets per recorded package
//
//   - max_alone_wall_seconds is the audit baseline (50% of the default
//     GO_TEST_TIMEOUT), checked when a task that changes a budgeted package
//     closes. It is measured alone, on host class m4 at load1 <= 15, and is not
//     enforced by make check.
//   - max_gate_wall_seconds is enforced by make check (70% of the default
//     GO_TEST_TIMEOUT, under make check's parallel load). make check compares
//     the package's `go test -json` Elapsed record against it.
//
// The max_* values are DERIVED from the default timeout the Makefile passes
// (--go-test-timeout; GO_TEST_TIMEOUT_DEFAULT, not a runner's raised
// GO_TEST_TIMEOUT) and validated against the ledger, so a hand-copied 300 or 420
// cannot drift silently.
//
// # Inputs and exit codes
//
// The caller passes the ledger and the timing file the `test` target wrote (a
// `go test -json` package-event subset under the build output). Following the
// internal/scripts convention: exit 0 is a pass, exit 1 is a genuine finding (a
// recorded package over its gate budget), and exit 2 is could-not-evaluate (a
// missing/empty/malformed ledger or timing file, derivation drift, or an
// unparsable timeout). A recorded package absent from the timing file was
// skipped by a path-filtered check; it is reported by name and is neither a
// pass nor a fail.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

const program = "check-package-budgets"

// ledger is the on-disk test/package-budgets.json schema.
type ledger struct {
	Comment []string `json:"comment"`
	Entries []entry  `json:"entries"`
}

// entry is one budgeted package. measured_* are recorded evidence; max_* are the
// enforced/audited budgets. measured_gate_wall_seconds is null until a full
// make check has measured it.
type entry struct {
	Package                  string   `json:"package"`
	MeasuredAloneWallSeconds *float64 `json:"measured_alone_wall_seconds"`
	MeasuredGateWallSeconds  *float64 `json:"measured_gate_wall_seconds"`
	MaxAloneWallSeconds      *int64   `json:"max_alone_wall_seconds"`
	MaxGateWallSeconds       *int64   `json:"max_gate_wall_seconds"`
	GOMAXPROCS               *int     `json:"GOMAXPROCS"`
	HostClass                string   `json:"host_class"`
	MeasurementCommand       string   `json:"measurement_command"`
}

// event is the package-level subset of a `go test -json` record.
type event struct {
	Action  string  `json:"Action"`
	Package string  `json:"Package"`
	Test    string  `json:"Test"`
	Elapsed float64 `json:"Elapsed"`
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// run is the whole checker, kept free of process-global state so a test can
// drive it with fixture files and capture its status.
func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(stderr)
	ledgerPath := flags.String("ledger", "", "path to test/package-budgets.json")
	timingsPath := flags.String("timings", "", "path to the go test -json timing file make check wrote")
	timeoutText := flags.String("go-test-timeout", "", "the default GO_TEST_TIMEOUT the budgets derive from (e.g. 10m)")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *ledgerPath == "" || *timingsPath == "" || *timeoutText == "" {
		fmt.Fprintf(stderr, "%s: --ledger, --timings and --go-test-timeout are required\n", program)
		return 2
	}
	timeout, err := time.ParseDuration(*timeoutText)
	if err != nil || timeout <= 0 {
		fmt.Fprintf(stderr, "%s: invalid --go-test-timeout %q: %v\n", program, *timeoutText, err)
		return 2
	}
	maxAlone, maxGate := deriveBudgets(timeout)

	l, err := readLedger(*ledgerPath, maxAlone, maxGate)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 2
	}
	timings, err := readTimings(*timingsPath)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 2
	}

	findings := 0
	for _, e := range l.Entries {
		result, ok := findTiming(timings, e.Package)
		if !ok || result.Action == "skip" {
			fmt.Fprintf(stdout, "SKIP %s: did not run in this check (path-filtered out)\n", e.Package)
			continue
		}
		if result.Elapsed > float64(*e.MaxGateWallSeconds) {
			fmt.Fprintf(stdout, "FAIL %s: gate wall %gs exceeds max_gate_wall_seconds=%ds\n",
				e.Package, result.Elapsed, *e.MaxGateWallSeconds)
			findings++
			continue
		}
		fmt.Fprintf(stdout, "OK %s: gate wall %gs <= max_gate_wall_seconds=%ds\n",
			e.Package, result.Elapsed, *e.MaxGateWallSeconds)
	}
	if findings > 0 {
		fmt.Fprintf(stderr, "%s: %d recorded package(s) exceeded their gate budget\n", program, findings)
		return 1
	}
	return 0
}

// deriveBudgets computes the two budgets from the one timeout. 50% is the audit
// baseline, 70% is the gate budget under make check's parallel load. Both are
// integer seconds.
func deriveBudgets(timeout time.Duration) (alone, gate int64) {
	seconds := int64(timeout / time.Second)
	return seconds / 2, seconds * 7 / 10
}

// readLedger parses and validates the ledger. Every enforced field is checked
// against the timeout-derived budget so a hand-copied constant cannot drift.
func readLedger(path string, maxAlone, maxGate int64) (ledger, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ledger{}, fmt.Errorf("read ledger %s: %w", path, err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return ledger{}, fmt.Errorf("ledger %s is empty", path)
	}
	var l ledger
	if err := json.Unmarshal(raw, &l); err != nil {
		return ledger{}, fmt.Errorf("ledger %s is invalid JSON: %w", path, err)
	}
	if len(l.Comment) == 0 || len(strings.TrimSpace(strings.Join(l.Comment, ""))) == 0 {
		return ledger{}, fmt.Errorf("ledger %s has no comment field documenting the budgets", path)
	}
	if len(l.Entries) == 0 {
		return ledger{}, fmt.Errorf("ledger %s has no entries", path)
	}
	seen := map[string]bool{}
	for i, e := range l.Entries {
		where := fmt.Sprintf("ledger %s entry %d", path, i)
		if strings.TrimSpace(e.Package) == "" {
			return ledger{}, fmt.Errorf("%s: missing package", where)
		}
		if seen[e.Package] {
			return ledger{}, fmt.Errorf("%s: duplicate package %q", where, e.Package)
		}
		seen[e.Package] = true
		if e.MeasuredAloneWallSeconds == nil {
			return ledger{}, fmt.Errorf("%s (%s): missing measured_alone_wall_seconds", where, e.Package)
		}
		if e.MaxAloneWallSeconds == nil || e.MaxGateWallSeconds == nil {
			return ledger{}, fmt.Errorf("%s (%s): missing max_alone_wall_seconds or max_gate_wall_seconds", where, e.Package)
		}
		if *e.MaxAloneWallSeconds != maxAlone {
			return ledger{}, fmt.Errorf("%s (%s): max_alone_wall_seconds=%d, want %d derived from the timeout",
				where, e.Package, *e.MaxAloneWallSeconds, maxAlone)
		}
		if *e.MaxGateWallSeconds != maxGate {
			return ledger{}, fmt.Errorf("%s (%s): max_gate_wall_seconds=%d, want %d derived from the timeout",
				where, e.Package, *e.MaxGateWallSeconds, maxGate)
		}
		if e.GOMAXPROCS == nil || *e.GOMAXPROCS < 1 {
			return ledger{}, fmt.Errorf("%s (%s): missing or non-positive GOMAXPROCS", where, e.Package)
		}
		if strings.TrimSpace(e.HostClass) == "" {
			return ledger{}, fmt.Errorf("%s (%s): missing host_class", where, e.Package)
		}
		if strings.TrimSpace(e.MeasurementCommand) == "" {
			return ledger{}, fmt.Errorf("%s (%s): missing measurement_command", where, e.Package)
		}
	}
	return l, nil
}

// readTimings parses the package-level `go test -json` records. A nonblank line
// that is not a JSON object is refused: the capture tool writes only well-formed
// records, so an unparsable line is a corrupt input rather than test output.
func readTimings(path string) (map[string]event, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read timing file %s: %w", path, err)
	}
	defer f.Close()
	events := map[string]event{}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return nil, fmt.Errorf("timing file %s has a non-JSON line: %w", path, err)
		}
		if ev.Test != "" {
			continue
		}
		if ev.Action != "pass" && ev.Action != "fail" && ev.Action != "skip" {
			continue
		}
		// Keep a real terminal result over a skip, and the largest elapsed seen.
		previous, ok := events[ev.Package]
		if !ok || (previous.Action == "skip" && ev.Action != "skip") || ev.Elapsed > previous.Elapsed {
			events[ev.Package] = ev
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read timing file %s: %w", path, err)
	}
	if len(events) == 0 {
		return nil, fmt.Errorf("timing file %s is empty", path)
	}
	return events, nil
}

// findTiming matches a repo-relative ledger path to the Go import path the test
// runner reported: the event package ends with "/" + the ledger path.
func findTiming(events map[string]event, ledgerPackage string) (event, bool) {
	if ev, ok := events[ledgerPackage]; ok {
		return ev, true
	}
	suffix := "/" + strings.Trim(ledgerPackage, "/")
	for name, ev := range events {
		if strings.HasSuffix(name, suffix) {
			return ev, true
		}
	}
	return event{}, false
}
