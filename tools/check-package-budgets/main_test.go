package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// writeFixture writes one ledger and one timing file and returns their paths.
// An empty string means "do not create that file". This is the same on-disk
// shape make check produces: the ledger is JSON and the timing file is the
// package-level subset of `go test -json` (one JSON object per line).
func writeFixture(t *testing.T, ledger, timings string) (ledgerPath, timingsPath string) {
	t.Helper()
	dir := t.TempDir()
	ledgerPath = filepath.Join(dir, "package-budgets.json")
	timingsPath = filepath.Join(dir, "test-package-budgets.jsonl")
	if ledger != "" {
		if err := os.WriteFile(ledgerPath, []byte(ledger), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if timings != "" {
		if err := os.WriteFile(timingsPath, []byte(timings), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return ledgerPath, timingsPath
}

// setHostClass pins the resolved host class for one checker invocation and
// restores the environment at cleanup, so a test can exercise several classes.
func setHostClass(t *testing.T, class string) {
	t.Helper()
	old, had := os.LookupEnv(budgetHostClassEnv)
	if err := os.Setenv(budgetHostClassEnv, class); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(budgetHostClassEnv, old)
		} else {
			_ = os.Unsetenv(budgetHostClassEnv)
		}
	})
}

// runFixture writes the two fixture files and drives the checker as the given
// host class.
func runFixture(t *testing.T, class, ledger, timings string) (int, string, string) {
	t.Helper()
	setHostClass(t, class)
	ledgerPath, timingsPath := writeFixture(t, ledger, timings)
	var stdout, stderr bytes.Buffer
	code := run([]string{"--ledger", ledgerPath, "--timings", timingsPath}, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

const m5DispatchLedger = `{
  "comment": ["max_alone_wall_seconds is 50% and max_gate_wall_seconds is 70% of the entry's timeout_seconds."],
  "entries": [
    {
      "package": "internal/daemon/dispatch",
      "host_class": "m5",
      "timeout_seconds": 600,
      "measured_alone_wall_seconds": 41.0,
      "measured_gate_wall_seconds": 45.6,
      "max_alone_wall_seconds": 300,
      "max_gate_wall_seconds": 420,
      "GOMAXPROCS": 3,
      "measurement_command": "go test -count=1 -json ./internal/daemon/dispatch"
    }
  ]
}`

const dispatchTiming = `{"Action":"pass","Package":"wefthq.dev/weft/internal/daemon/dispatch","Elapsed":45.6}` + "\n"

// TestBudgetDiscrimination is the core contract: an under-budget package
// passes, an over-budget package fails and names the package and its cost. The
// resolved host class is printed so a misfiled ledger is diagnosable.
func TestBudgetDiscrimination(t *testing.T) {
	code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, dispatchTiming)
	if code != 0 {
		t.Fatalf("under budget: exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "host class: m5") || !strings.Contains(stdout, "runtime.NumCPU=") {
		t.Fatalf("under budget: resolved class not printed: %q", stdout)
	}
	if !strings.Contains(stdout, "internal/daemon/dispatch") {
		t.Fatalf("under budget: report did not name the package: %q", stdout)
	}

	over := `{"Action":"pass","Package":"wefthq.dev/weft/internal/daemon/dispatch","Elapsed":421.5}` + "\n"
	code, stdout, stderr = runFixture(t, "m5", m5DispatchLedger, over)
	if code != 1 {
		t.Fatalf("over budget: exit=%d want 1 stderr=%q stdout=%q", code, stderr, stdout)
	}
	for _, want := range []string{"internal/daemon/dispatch", "421.5", "420"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("over budget: report missing %q: %q", want, stdout)
		}
	}
}

// TestSameTimingPerHostClassBudget proves the SAME timing file passes against
// its own class's budget and fails against another class's tighter budget.
func TestSameTimingPerHostClassBudget(t *testing.T) {
	ledger := `{
  "comment": ["per-class budgets"],
  "entries": [
    {"package":"internal/cli","host_class":"ci","timeout_seconds":1800,"max_alone_wall_seconds":900,"max_gate_wall_seconds":1260,"evidence":["run fixture"]},
    {"package":"internal/cli","host_class":"tight","timeout_seconds":200,"max_alone_wall_seconds":100,"max_gate_wall_seconds":140,"evidence":["run fixture"]}
  ]
}`
	timings := `{"Action":"pass","Package":"wefthq.dev/weft/internal/cli","Elapsed":500}` + "\n"

	code, stdout, stderr := runFixture(t, "ci", ledger, timings)
	if code != 0 {
		t.Fatalf("ci class: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "max_gate_wall_seconds=1260s") {
		t.Fatalf("ci class did not use the ci budget: %q", stdout)
	}

	code, stdout, stderr = runFixture(t, "tight", ledger, timings)
	if code != 1 {
		t.Fatalf("tight class: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "exceeds max_gate_wall_seconds=140s") {
		t.Fatalf("tight class did not use the tighter budget: %q", stdout)
	}
}

// TestCIHostClassEntry proves a run labelled with the CI class is checked
// against the CI entry, not the maintainer entry. The CI budget (1260 s) passes
// a timing the maintainer budget (420 s) would reject.
func TestCIHostClassEntry(t *testing.T) {
	ledger := `{
  "comment": ["per-class budgets"],
  "entries": [
    {"package":"plugins/weft-local/pluginserver","host_class":"github-ubuntu-24.04","timeout_seconds":1800,"max_alone_wall_seconds":900,"max_gate_wall_seconds":1260,"evidence":["run 48821342316 attempt 2: 489.689"]},
    {"package":"plugins/weft-local/pluginserver","host_class":"m5","timeout_seconds":600,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"measurement_command":"go test ./plugins/weft-local/pluginserver"}
  ]
}`
	timings := `{"Action":"pass","Package":"wefthq.dev/weft/plugins/weft-local/pluginserver","Elapsed":489.689}` + "\n"

	code, stdout, stderr := runFixture(t, "github-ubuntu-24.04", ledger, timings)
	if code != 0 {
		t.Fatalf("ci label: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "github-ubuntu-24.04") || !strings.Contains(stdout, "max_gate_wall_seconds=1260s") {
		t.Fatalf("ci label did not use the CI entry: %q", stdout)
	}

	code, stdout, stderr = runFixture(t, "m5", ledger, timings)
	if code != 1 {
		t.Fatalf("m5 label: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "exceeds max_gate_wall_seconds=420s") {
		t.Fatalf("m5 label did not use the m5 entry: %q", stdout)
	}
}

// TestUnbudgetedClassReported proves a package recorded for another class is
// named as unbudgeted here: neither a pass nor a fail.
func TestUnbudgetedClassReported(t *testing.T) {
	code, stdout, stderr := runFixture(t, "other", m5DispatchLedger, dispatchTiming)
	if code != 0 {
		t.Fatalf("unbudgeted class must not fail: exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "UNBUDGETED internal/daemon/dispatch on other") {
		t.Fatalf("unbudgeted package not named: %q", stdout)
	}
}

// TestDuplicatePackageClassRefused proves a repeated (package, host_class) pair
// is refused while the same package on a different class is allowed.
func TestDuplicatePackageClassRefused(t *testing.T) {
	entry := func(class string, timeout, alone, gate int, tail string) string {
		return `{"package":"a/b","host_class":"` + class + `","timeout_seconds":` + strconv.Itoa(timeout) +
			`,"max_alone_wall_seconds":` + strconv.Itoa(alone) + `,"max_gate_wall_seconds":` + strconv.Itoa(gate) + `,` + tail + `}`
	}
	dup := `{"comment":["x"],"entries":[` +
		entry("m5", 600, 300, 420, `"measurement_command":"go test ./a/b"`) + `,` +
		entry("m5", 600, 300, 420, `"measurement_command":"go test ./a/b"`) + `]}`
	code, _, stderr := runFixture(t, "m5", dup, dispatchTiming)
	if code != 2 || !strings.Contains(stderr, "duplicate") {
		t.Fatalf("duplicate (package, class): exit=%d stderr=%q", code, stderr)
	}

	allowed := `{"comment":["x"],"entries":[` +
		entry("m5", 600, 300, 420, `"measurement_command":"go test ./a/b"`) + `,` +
		entry("ci", 1800, 900, 1260, `"evidence":["run fixture"]`) + `]}`
	timings := `{"Action":"pass","Package":"wefthq.dev/weft/a/b","Elapsed":1}` + "\n"
	code, _, stderr = runFixture(t, "m5", allowed, timings)
	if code != 0 {
		t.Fatalf("same package on two classes must be allowed: exit=%d stderr=%q", code, stderr)
	}
}

// TestDerivationDriftRefused proves the checker refuses max_* that are not
// 50%/70% of the entry's recorded timeout basis.
func TestDerivationDriftRefused(t *testing.T) {
	cases := []struct {
		name        string
		timeout     string
		alone, gate string
	}{
		{"maintainer_gate", "600", "300", "999"},
		{"maintainer_alone", "600", "111", "420"},
		{"ci_basis", "1800", "50", "70"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ledger := `{"comment":["x"],"entries":[{"package":"a/b","host_class":"m5","timeout_seconds":` + tc.timeout +
				`,"max_alone_wall_seconds":` + tc.alone + `,"max_gate_wall_seconds":` + tc.gate +
				`,"measurement_command":"go test ./a/b"}]}`
			code, _, stderr := runFixture(t, "m5", ledger, dispatchTiming)
			if code != 2 {
				t.Fatalf("drift: exit=%d want 2 stderr=%q", code, stderr)
			}
			if !strings.Contains(stderr, "derived") {
				t.Fatalf("drift refusal did not cite the derivation: %q", stderr)
			}
		})
	}
}

// TestCouldNotEvaluate covers unreadable inputs: missing/empty ledger or timing
// file, malformed JSON, missing required fields, and the absence of every field
// the checker needs to enforce a budget.
func TestCouldNotEvaluate(t *testing.T) {
	valid := `{"comment":["x"],"entries":[{"package":"a/b","host_class":"m5","timeout_seconds":600,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"measurement_command":"go test ./a/b"}]}`
	validTiming := `{"Action":"pass","Package":"wefthq.dev/weft/a/b","Elapsed":1}` + "\n"
	cases := []struct {
		name    string
		ledger  string
		timings string
	}{
		{"missing ledger", "", validTiming},
		{"empty ledger", "", validTiming},
		{"missing timings", valid, ""},
		{"empty timings", valid, ""},
		{"malformed ledger", `{`, validTiming},
		{"malformed timings", valid, "not json\n"},
		{"no entries", `{"comment":["x"],"entries":[]}`, validTiming},
		{"missing package", `{"comment":["x"],"entries":[{"host_class":"m5","timeout_seconds":600,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"measurement_command":"go test ./a/b"}]}`, validTiming},
		{"missing class", `{"comment":["x"],"entries":[{"package":"a/b","timeout_seconds":600,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"measurement_command":"go test ./a/b"}]}`, validTiming},
		{"missing basis", `{"comment":["x"],"entries":[{"package":"a/b","host_class":"m5","max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"measurement_command":"go test ./a/b"}]}`, validTiming},
		{"zero basis", `{"comment":["x"],"entries":[{"package":"a/b","host_class":"m5","timeout_seconds":0,"max_alone_wall_seconds":0,"max_gate_wall_seconds":0,"measurement_command":"go test ./a/b"}]}`, validTiming},
		{"bad gomaxprocs", `{"comment":["x"],"entries":[{"package":"a/b","host_class":"m5","timeout_seconds":600,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"GOMAXPROCS":0,"measurement_command":"go test ./a/b"}]}`, validTiming},
		{"no provenance", `{"comment":["x"],"entries":[{"package":"a/b","host_class":"m5","timeout_seconds":600,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420}]}`, validTiming},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ledger := tc.ledger
			if tc.name == "empty ledger" {
				ledger = ""
			}
			setHostClass(t, "m5")
			ledgerPath, timingsPath := writeFixture(t, ledger, tc.timings)
			if tc.name == "empty ledger" {
				if err := os.WriteFile(ledgerPath, []byte{}, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name == "empty timings" {
				if err := os.WriteFile(timingsPath, []byte{}, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			var stdout, stderr bytes.Buffer
			code := run([]string{"--ledger", ledgerPath, "--timings", timingsPath}, &stdout, &stderr)
			if code != 2 {
				t.Fatalf("exit=%d want 2 (could not evaluate); stdout=%q stderr=%q", code, stdout.String(), stderr.String())
			}
			if !strings.Contains(stderr.String(), "check-package-budgets") {
				t.Fatalf("refusal did not identify the checker: %q", stderr.String())
			}
		})
	}
}

// TestSkippedPackageIsReported proves a recorded package that did not run in a
// path-filtered check is named as skipped and does not become a pass or a fail.
func TestSkippedPackageIsReported(t *testing.T) {
	ledger := `{
  "comment": ["x"],
  "entries": [
    {"package":"internal/cli","host_class":"m5","timeout_seconds":600,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"measurement_command":"go test ./internal/cli"},
    {"package":"internal/daemon/dispatch","host_class":"m5","timeout_seconds":600,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"measurement_command":"go test ./internal/daemon/dispatch"}
  ]
}`
	timings := `{"Action":"pass","Package":"wefthq.dev/weft/internal/cli","Elapsed":10}` + "\n"

	code, stdout, stderr := runFixture(t, "m5", ledger, timings)
	if code != 0 {
		t.Fatalf("skipped package must not fail the check: exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "internal/daemon/dispatch") || !strings.Contains(stdout, "SKIP") {
		t.Fatalf("skipped package not reported by name: %q", stdout)
	}
	for _, line := range strings.Split(stdout, "\n") {
		if strings.Contains(line, "internal/daemon/dispatch") && strings.Contains(line, "OK") {
			t.Fatalf("skipped package reported as pass: %q", line)
		}
	}
}

// TestSkipActionIsSkipped proves a `go test -json` skip event (no test files or
// a skipped package) is treated as skipped, never as a zero-cost pass.
func TestSkipActionIsSkipped(t *testing.T) {
	timings := `{"Action":"skip","Package":"wefthq.dev/weft/internal/daemon/dispatch","Elapsed":0}` + "\n"
	code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, timings)
	if code != 0 {
		t.Fatalf("skip action must not fail: exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "SKIP") {
		t.Fatalf("skip action not reported as skipped: %q", stdout)
	}
}

// The real ledger must satisfy the exact schema the checker enforces. This is
// a guardrail test over the committed tree, not a fixture.
func TestCommittedLedgerIsValid(t *testing.T) {
	l, err := readLedger("../../test/package-budgets.json")
	if err != nil {
		t.Fatalf("committed ledger failed schema validation: %v", err)
	}
	if len(l.Entries) == 0 {
		t.Fatal("committed ledger has no entries")
	}
	for _, e := range l.Entries {
		if e.Package == "internal/cli" {
			t.Fatal("internal/cli entry must not be committed until the supervisor supplies its numbers")
		}
	}
}

// TestCommittedLedgerBasesMatchSources validates the recorded timeout bases
// against the sources that set them: the CI class against ci-check's exports,
// and the maintainer class against the Makefile's default. It also pins the
// per-class evidence shape (CI is gate-only, maintainer is alone-only).
func TestCommittedLedgerBasesMatchSources(t *testing.T) {
	ciCheck, err := os.ReadFile("../../.github/scripts/ci-check")
	if err != nil {
		t.Fatal(err)
	}
	ciLabel, err := lineValue(string(ciCheck), `(?m)^export\s+WEFT_PACKAGE_BUDGET_HOST_CLASS=(\S+)\s*$`)
	if err != nil {
		t.Fatalf("ci-check host class: %v", err)
	}
	ciTimeoutText, err := lineValue(string(ciCheck), `(?m)^export\s+GO_TEST_TIMEOUT=(\S+)\s*$`)
	if err != nil {
		t.Fatalf("ci-check timeout: %v", err)
	}
	ciTimeout, err := time.ParseDuration(ciTimeoutText)
	if err != nil {
		t.Fatal(err)
	}

	makefile, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	m5TimeoutText, err := lineValue(string(makefile), `(?m)^GO_TEST_TIMEOUT_DEFAULT\s*\?=\s*(\S+)\s*$`)
	if err != nil {
		t.Fatalf("Makefile default timeout: %v", err)
	}
	m5Timeout, err := time.ParseDuration(m5TimeoutText)
	if err != nil {
		t.Fatal(err)
	}

	l, err := readLedger("../../test/package-budgets.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range l.Entries {
		switch e.HostClass {
		case ciLabel:
			if *e.TimeoutSeconds != int64(ciTimeout/time.Second) {
				t.Errorf("CI entry %s basis=%ds, want ci-check timeout %s", e.Package, *e.TimeoutSeconds, ciTimeout)
			}
			if e.MeasuredAloneWallSeconds != nil {
				t.Errorf("CI entry %s must not carry an alone measurement", e.Package)
			}
			if e.MeasuredGateWallSeconds == nil {
				t.Errorf("CI entry %s must carry a gate measurement", e.Package)
			}
			if len(e.Evidence) == 0 {
				t.Errorf("CI entry %s must cite the run ids in evidence", e.Package)
			}
			if e.GOMAXPROCS != nil {
				t.Errorf("CI entry %s must not guess GOMAXPROCS", e.Package)
			}
		case "m5":
			if *e.TimeoutSeconds != int64(m5Timeout/time.Second) {
				t.Errorf("m5 entry %s basis=%ds, want Makefile default %s", e.Package, *e.TimeoutSeconds, m5Timeout)
			}
			if e.MeasuredAloneWallSeconds == nil {
				t.Errorf("m5 entry %s must carry an alone measurement", e.Package)
			}
			if e.MeasuredGateWallSeconds != nil {
				t.Errorf("m5 entry %s must leave the gate measurement to the supervisor", e.Package)
			}
			if e.GOMAXPROCS == nil {
				t.Errorf("m5 entry %s must record GOMAXPROCS", e.Package)
			}
		default:
			t.Errorf("unexpected host class %q", e.HostClass)
		}
	}
}

// lineValue extracts the first capture group matching pattern.
func lineValue(text, pattern string) (string, error) {
	re := regexp.MustCompile(pattern)
	match := re.FindStringSubmatch(text)
	if match == nil {
		return "", fmt.Errorf("pattern not found: %s", pattern)
	}
	return strings.TrimSpace(match[1]), nil
}
