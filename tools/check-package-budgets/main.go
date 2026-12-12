// Command check-package-budgets enforces the per-package wall-time budgets in
// test/package-budgets.json against the timings make check recorded.
//
// # Why this gate exists
//
// GO_TEST_TIMEOUT is a per-package `go test` timeout. A package that drifts
// toward it is invisible until the timeout itself flips the run red, and a
// package that merely grows is invisible entirely. New tests land one at a
// time; each is cheap, and the aggregate creep is nobody's signal. This gate
// turns that creep into a recorded number with a budget and a failing check:
// internal/cli drifted from 431 s to 601 s (a FAIL) against the 600 s timeout
// before anything recorded or flagged it.
//
// # Budgets are per host class
//
// A recorded package's budget is only meaningful on the host class it was
// measured on: a 4-CPU hosted runner and a maintainer workstation do not share
// a wall-time distribution. Each entry therefore carries its own host_class and
// its own timeout_seconds basis, and the checker enforces the entry for the
// class it resolves on this run. A package recorded for some class but not for
// the resolved one is reported "unbudgeted on <class>" by name and is neither a
// pass nor a fail. A duplicate (package, host_class) pair is refused.
//
// The class comes from WEFT_PACKAGE_BUDGET_HOST_CLASS when set (CI exports a
// stable label there; GitHub's hosted runner CPU model varies, so the CI class
// must not depend on the exact hardware string). An explicit label is the ONLY
// way to select a class that is not the runtime's. Otherwise it is derived from
// e2ehost's runtime host class: on Darwin the "Apple M<n>" brand yields "m<n>",
// and any other host falls back to a compact os-arch-<cpus>cpu label. The
// derived identity matches entries exactly, never by similarity, so a Linux
// runner does not masquerade as the GitHub class. The checker prints the class
// it resolved and runtime.NumCPU().
//
// # Derivation
//
// max_alone_wall_seconds is 50% of the entry's recorded timeout_seconds. An
// entry WITHOUT measurements derives max_gate_wall_seconds as 70% of that basis.
// An entry WITH per-run measurements carries a measured CI budget:
// max_gate_wall_seconds is 1.25x the highest measured gate wall, rounded up to
// the next 10 s, and may not exceed the class ceiling of 70% of the basis. The
// checker recomputes it from the measurements and refuses a mismatch or an
// over-ceiling entry, so a hand-copied budget cannot drift from the numbers.
// A recorded measurement that exceeds its budget is the truth, not an error:
// the ledger keeps it and the entry must set over_budget and name a
// remediation (neutral prose, never a work-item ID), which the gate prints when
// it reports the package by name (including when the package's go test Action
// is fail).
//
// # Inputs and exit codes
//
// The caller passes the ledger and the timing file the `test` target wrote (a
// `go test -json` package-event subset under the build output). Following the
// internal/scripts convention: exit 0 is a pass, exit 1 is a genuine finding (a
// recorded package over its gate budget), and exit 2 is could-not-evaluate (a
// missing/empty/malformed ledger or timing file, derivation drift, or a
// duplicate or incomplete entry). A recorded package absent from the timing file
// was skipped by a path-filtered check; it is reported by name. The timing file
// is append-only (the parallel and serial legs both write it), and a package
// recorded more than once is enforced at its largest Elapsed.
package main

import (
	"bufio"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"runtime"
	"strings"

	"wefthq.dev/weft/internal/testutil/e2ehost"
)

const program = "check-package-budgets"

// budgetHostClassEnv pins the host class. CI exports a stable label because the
// hosted runner's CPU model varies; absent it the checker derives the class
// from the runtime host.
const budgetHostClassEnv = "WEFT_PACKAGE_BUDGET_HOST_CLASS"

// ledger is the on-disk test/package-budgets.json schema.
type ledger struct {
	Comment []string `json:"comment"`
	Entries []entry  `json:"entries"`
}

// entry is one budgeted (package, host_class) pair. measured_* are recorded
// evidence; max_alone is half the timeout_seconds basis. An entry with
// measurements carries a MEASURED CI budget: max_gate must equal the rule
// applied to the highest measured gate wall and stay under the class ceiling.
// An entry without measurements derives max_gate as 70% of the basis. The
// maintainer classes (m5, m4) record an alone measurement and its command; a CI
// entry records gate measurements, omits GOMAXPROCS, and leaves measured_alone
// null (alone baselines are audited only on the pinned maintainer classes). An
// entry whose measured gate exceeds its budget is a recorded overrun: it must
// set over_budget and name a remediation (neutral prose describing the work,
// never a work-item ID), so a known overrun cannot be recorded silently or
// hidden behind a raised budget.
type entry struct {
	Package                  string        `json:"package"`
	HostClass                string        `json:"host_class"`
	TimeoutSeconds           *int64        `json:"timeout_seconds"`
	MeasuredAloneWallSeconds *float64      `json:"measured_alone_wall_seconds"`
	MeasuredGateWallSeconds  *float64      `json:"measured_gate_wall_seconds"`
	MaxAloneWallSeconds      *int64        `json:"max_alone_wall_seconds"`
	MaxGateWallSeconds       *int64        `json:"max_gate_wall_seconds"`
	GOMAXPROCS               *int          `json:"GOMAXPROCS"`
	GateGOMAXPROCS           *int          `json:"gate_gomaxprocs"`
	MeasurementCommand       string        `json:"measurement_command"`
	Measurements             []measurement `json:"measurements"`
	Evidence                 []string      `json:"evidence"`
	OverBudget               bool          `json:"over_budget"`
	TimedOut                 bool          `json:"timed_out"`
	Remediation              string        `json:"remediation"`
}

// measurement is one public-runner gate observation behind a measured CI budget.
type measurement struct {
	Run             string  `json:"run"`
	Attempt         int     `json:"attempt"`
	Head            string  `json:"head"`
	GateWallSeconds float64 `json:"gate_wall_seconds"`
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
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if *ledgerPath == "" || *timingsPath == "" {
		fmt.Fprintf(stderr, "%s: --ledger and --timings are required\n", program)
		return 2
	}

	class := resolveHostClass(os.Getenv)
	fmt.Fprintf(stdout, "host class: %s (runtime.NumCPU=%d)\n", class, runtime.NumCPU())

	l, err := readLedger(*ledgerPath)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 2
	}
	timings, err := readTimings(*timingsPath)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", program, err)
		return 2
	}

	// Preserve ledger order while visiting each package once, and index the
	// entries by (package, class) for the resolved-class lookup.
	packages := make([]string, 0, len(l.Entries))
	byKey := make(map[[2]string]entry, len(l.Entries))
	seenPackage := map[string]bool{}
	for _, e := range l.Entries {
		if !seenPackage[e.Package] {
			seenPackage[e.Package] = true
			packages = append(packages, e.Package)
		}
		byKey[[2]string{e.Package, e.HostClass}] = e
	}

	findings := 0
	for _, pkg := range packages {
		e, ok := byKey[[2]string{pkg, class}]
		if !ok {
			fmt.Fprintf(stdout, "UNBUDGETED %s on %s\n", pkg, class)
			continue
		}
		result, ok := findTiming(timings, pkg)
		if !ok || result.Action == "skip" {
			fmt.Fprintf(stdout, "SKIP %s: did not run in this check (path-filtered out)\n", pkg)
			continue
		}
		if result.Elapsed > float64(*e.MaxGateWallSeconds) {
			detail := ""
			if strings.TrimSpace(e.Remediation) != "" {
				detail = " (over budget; remediation: " + e.Remediation + ")"
			}
			fmt.Fprintf(stdout, "FAIL %s: gate wall %gs exceeds max_gate_wall_seconds=%ds%s\n",
				pkg, result.Elapsed, *e.MaxGateWallSeconds, detail)
			findings++
			continue
		}
		fmt.Fprintf(stdout, "OK %s: gate wall %gs <= max_gate_wall_seconds=%ds\n",
			pkg, result.Elapsed, *e.MaxGateWallSeconds)
	}
	if findings > 0 {
		fmt.Fprintf(stderr, "%s: %d recorded package(s) exceeded their gate budget\n", program, findings)
		return 1
	}
	return 0
}

// runtimeHostClass is the runtime-class probe. It is a variable so a test can
// exercise a non-Darwin runtime without the explicit CI label.
var runtimeHostClass = e2ehost.RuntimeCPUHostClass

// resolveHostClass returns the ledger key for this run. An explicit environment
// label is the ONLY way to select a non-runtime class (CI exports one because
// the hosted runner CPU model varies); otherwise reuse e2ehost's runtime host
// class and reduce it to a stable label. The runtime class fields are populated
// even when hardware classification is unavailable, so the fallback always has
// OS/arch/CPUs. The derived identity matches entries exactly, never by
// similarity.
func resolveHostClass(getenv func(string) string) string {
	if label := strings.TrimSpace(getenv(budgetHostClassEnv)); label != "" {
		return label
	}
	host, _ := runtimeHostClass()
	if label := appleClassLabel(host.Hardware); label != "" {
		return label
	}
	return fmt.Sprintf("%s-%s-%dcpu", host.OS, host.Arch, host.LogicalCPUs)
}

var appleModelRe = regexp.MustCompile(`Apple M([0-9]+)`)

// appleClassLabel reduces e2ehost's Darwin hardware string
// (`hw.model=Mac17,14 machdep.cpu.brand_string=Apple M5 Max`) to the stable
// "m5" class. The exact hw.model varies within a class, so it is not the key.
func appleClassLabel(hardware string) string {
	if m := appleModelRe.FindStringSubmatch(hardware); m != nil {
		return "m" + m[1]
	}
	return ""
}

// deriveBudgets computes the pair budget from one timeout basis: the alone
// baseline is 50% and the derived gate budget is 70%.
func deriveBudgets(timeoutSeconds int64) (alone, gate int64) {
	return timeoutSeconds / 2, timeoutSeconds * 7 / 10
}

// measuredBudget applies the CI-class rule: 1.25x the highest measured gate
// wall, rounded up to the next 10 s. Callers also enforce the class ceiling of
// 70% of the timeout basis.
func measuredBudget(highest float64) int64 {
	return int64(math.Ceil(highest*1.25/10)) * 10
}

// readLedger parses and validates the ledger. Every entry's max_* is checked
// against its recorded timeout basis, and a duplicate (package, host_class) is
// refused while the same package on a different class is allowed.
func readLedger(path string) (ledger, error) {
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
	seen := map[[2]string]bool{}
	for i, e := range l.Entries {
		where := fmt.Sprintf("ledger %s entry %d", path, i)
		if strings.TrimSpace(e.Package) == "" {
			return ledger{}, fmt.Errorf("%s: missing package", where)
		}
		if strings.TrimSpace(e.HostClass) == "" {
			return ledger{}, fmt.Errorf("%s (%s): missing host_class", where, e.Package)
		}
		if e.TimeoutSeconds == nil || *e.TimeoutSeconds <= 0 {
			return ledger{}, fmt.Errorf("%s (%s on %s): missing or non-positive timeout_seconds", where, e.Package, e.HostClass)
		}
		if e.MaxAloneWallSeconds == nil || e.MaxGateWallSeconds == nil {
			return ledger{}, fmt.Errorf("%s (%s on %s): missing max_alone_wall_seconds or max_gate_wall_seconds", where, e.Package, e.HostClass)
		}
		alone, gate := deriveBudgets(*e.TimeoutSeconds)
		if *e.MaxAloneWallSeconds != alone {
			return ledger{}, fmt.Errorf("%s (%s on %s): max_alone_wall_seconds=%d, want %d derived from timeout_seconds=%d",
				where, e.Package, e.HostClass, *e.MaxAloneWallSeconds, alone, *e.TimeoutSeconds)
		}
		if len(e.Measurements) > 0 {
			highest := 0.0
			for j, m := range e.Measurements {
				if strings.TrimSpace(m.Run) == "" || m.Attempt < 1 || strings.TrimSpace(m.Head) == "" || m.GateWallSeconds <= 0 {
					return ledger{}, fmt.Errorf("%s (%s on %s): measurement %d is incomplete", where, e.Package, e.HostClass, j)
				}
				highest = math.Max(highest, m.GateWallSeconds)
			}
			if e.MeasuredGateWallSeconds == nil || *e.MeasuredGateWallSeconds != highest {
				return ledger{}, fmt.Errorf("%s (%s on %s): measured_gate_wall_seconds must equal the highest measurement %g", where, e.Package, e.HostClass, highest)
			}
			want := measuredBudget(highest)
			if *e.MaxGateWallSeconds != want {
				return ledger{}, fmt.Errorf("%s (%s on %s): max_gate_wall_seconds=%d, want %d measured from the evidence", where, e.Package, e.HostClass, *e.MaxGateWallSeconds, want)
			}
			if ceiling := *e.TimeoutSeconds * 7 / 10; want > ceiling {
				return ledger{}, fmt.Errorf("%s (%s on %s): measured max_gate_wall_seconds=%d exceeds the class ceiling %d", where, e.Package, e.HostClass, want, ceiling)
			}
		} else if *e.MaxGateWallSeconds != gate {
			return ledger{}, fmt.Errorf("%s (%s on %s): max_gate_wall_seconds=%d, want %d derived from timeout_seconds=%d",
				where, e.Package, e.HostClass, *e.MaxGateWallSeconds, gate, *e.TimeoutSeconds)
		}
		if e.GOMAXPROCS != nil && *e.GOMAXPROCS < 1 {
			return ledger{}, fmt.Errorf("%s (%s on %s): non-positive GOMAXPROCS", where, e.Package, e.HostClass)
		}
		if e.GateGOMAXPROCS != nil && *e.GateGOMAXPROCS < 1 {
			return ledger{}, fmt.Errorf("%s (%s on %s): non-positive gate_gomaxprocs", where, e.Package, e.HostClass)
		}
		if e.MeasuredGateWallSeconds != nil && float64(*e.MaxGateWallSeconds) < *e.MeasuredGateWallSeconds {
			if !e.OverBudget {
				return ledger{}, fmt.Errorf("%s (%s on %s): measured gate %g exceeds budget %d but over_budget is not set",
					where, e.Package, e.HostClass, *e.MeasuredGateWallSeconds, *e.MaxGateWallSeconds)
			}
			if strings.TrimSpace(e.Remediation) == "" {
				return ledger{}, fmt.Errorf("%s (%s on %s): over budget (%g > %d) but no remediation",
					where, e.Package, e.HostClass, *e.MeasuredGateWallSeconds, *e.MaxGateWallSeconds)
			}
		}
		if e.OverBudget && strings.TrimSpace(e.Remediation) == "" {
			return ledger{}, fmt.Errorf("%s (%s on %s): over_budget set but no remediation", where, e.Package, e.HostClass)
		}
		if strings.TrimSpace(e.MeasurementCommand) == "" && len(e.Measurements) == 0 && len(e.Evidence) == 0 {
			return ledger{}, fmt.Errorf("%s (%s on %s): missing measurement_command, measurements or evidence", where, e.Package, e.HostClass)
		}
		key := [2]string{e.Package, e.HostClass}
		if seen[key] {
			return ledger{}, fmt.Errorf("%s: duplicate package %q on host class %q", where, e.Package, e.HostClass)
		}
		seen[key] = true
	}
	return l, nil
}

// readTimings parses the package-level `go test -json` records. A nonblank line
// that is not a JSON object is refused: the capture tool writes only well-formed
// records, so an unparsable line is a corrupt input rather than test output.
// When a package appears more than once (a rerun, or the same package in both
// legs), the LARGEST Elapsed is kept, so the budget is enforced against the
// worst observed cost and a later cheap record cannot lower it.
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
		// The capture file is append-only across both legs and any rerun, so MAX
		// (not last) is what keeps the enforced cost from being lowered.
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
