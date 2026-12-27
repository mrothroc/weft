package main

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/testutil/e2ehost"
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

// ciInternalCLILedger is the real public-runner internal/cli entry: the highest
// measured gate wall (593.554 s) times 1.25, rounded up to 10 s, is 750 s.
const ciInternalCLILedger = `{
  "comment": ["measured CI budget: max_gate is 1.25x the highest measured gate wall rounded up to 10 s, capped at 70% of the class timeout."],
  "entries": [
    {
      "package": "internal/cli",
      "host_class": "github-ubuntu-24.04",
      "timeout_seconds": 1800,
      "measured_alone_wall_seconds": null,
      "measured_gate_wall_seconds": 593.554,
      "max_alone_wall_seconds": 900,
      "max_gate_wall_seconds": 750,
      "measurements": [
        {"run":"48821342316","attempt":1,"head":"eae1378","gate_wall_seconds":593.554},
        {"run":"48821342316","attempt":2,"head":"eae1378","gate_wall_seconds":555.996},
        {"run":"48809898871","attempt":1,"head":"c3ed9a1","gate_wall_seconds":398.482}
      ]
    }
  ]
}`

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
// its own class's measured budget and fails against another class's tighter
// budget.
func TestSameTimingPerHostClassBudget(t *testing.T) {
	ledger := `{
  "comment": ["per-class budgets"],
  "entries": [
    {"package":"internal/cli","host_class":"ci","timeout_seconds":1800,"max_alone_wall_seconds":900,"max_gate_wall_seconds":750,"measured_gate_wall_seconds":593.554,"measurements":[{"run":"r","attempt":1,"head":"h","gate_wall_seconds":593.554}]},
    {"package":"internal/cli","host_class":"tight","timeout_seconds":800,"max_alone_wall_seconds":400,"max_gate_wall_seconds":560,"measurement_command":"go test ./internal/cli"}
  ]
}`
	timings := `{"Action":"pass","Package":"wefthq.dev/weft/internal/cli","Elapsed":593.554}` + "\n"

	code, stdout, stderr := runFixture(t, "ci", ledger, timings)
	if code != 0 {
		t.Fatalf("ci class: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "max_gate_wall_seconds=750s") {
		t.Fatalf("ci class did not use the measured ci budget: %q", stdout)
	}

	code, stdout, stderr = runFixture(t, "tight", ledger, timings)
	if code != 1 {
		t.Fatalf("tight class: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "exceeds max_gate_wall_seconds=560s") {
		t.Fatalf("tight class did not use the tighter budget: %q", stdout)
	}
}

// TestCIHostClassEntry proves a run labelled with the CI class is checked
// against the 750 s internal/cli CI entry: it passes at 593.554 and fails at
// 760.
func TestCIHostClassEntry(t *testing.T) {
	pass := `{"Action":"pass","Package":"wefthq.dev/weft/internal/cli","Elapsed":593.554}` + "\n"
	code, stdout, stderr := runFixture(t, "github-ubuntu-24.04", ciInternalCLILedger, pass)
	if code != 0 {
		t.Fatalf("ci pass: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "github-ubuntu-24.04") || !strings.Contains(stdout, "max_gate_wall_seconds=750s") {
		t.Fatalf("ci label did not use the CI entry: %q", stdout)
	}

	fail := `{"Action":"pass","Package":"wefthq.dev/weft/internal/cli","Elapsed":760}` + "\n"
	code, stdout, stderr = runFixture(t, "github-ubuntu-24.04", ciInternalCLILedger, fail)
	if code != 1 {
		t.Fatalf("ci fail: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "exceeds max_gate_wall_seconds=750s") {
		t.Fatalf("ci label did not use the 750 s budget: %q", stdout)
	}
}

// TestMeasuredCIBudgetRule proves the checker recomputes a measurement-bearing
// entry's max_gate from its per-run evidence (1.25x the highest, rounded up to
// 10 s, capped at 70% of the basis), so the rule cannot drift from the numbers.
func TestMeasuredCIBudgetRule(t *testing.T) {
	entry := func(maxGate, measuredGate, measurements string) string {
		return `{"comment":["x"],"entries":[{"package":"a/b","host_class":"github-ubuntu-24.04","timeout_seconds":1800,` +
			`"measured_gate_wall_seconds":` + measuredGate +
			`,"max_alone_wall_seconds":900,"max_gate_wall_seconds":` + maxGate + `,"measurements":[` + measurements + `]}]}`
	}
	timings := `{"Action":"pass","Package":"wefthq.dev/weft/a/b","Elapsed":1}` + "\n"
	one := `{"run":"r","attempt":1,"head":"h","gate_wall_seconds":489.689}`

	if code, _, stderr := runFixture(t, "github-ubuntu-24.04", entry("620", "489.689", one), timings); code != 0 {
		t.Fatalf("correct measured budget: exit=%d stderr=%q", code, stderr)
	}
	if code, _, stderr := runFixture(t, "github-ubuntu-24.04", entry("1260", "489.689", one), timings); code != 2 {
		t.Fatalf("hand-copied 1260 must be refused: exit=%d stderr=%q", code, stderr)
	}
	over := `{"run":"r","attempt":1,"head":"h","gate_wall_seconds":1100}`
	if code, _, stderr := runFixture(t, "github-ubuntu-24.04", entry("1380", "1100", over), timings); code != 2 {
		t.Fatalf("over-ceiling budget must be refused: exit=%d stderr=%q", code, stderr)
	}
}

// TestRuntimeClassDoesNotMasqueradeAsCI proves an explicitly-labelled class is
// the only way to select the CI entries. A Linux runtime-derived class without
// the label must match entries by exact identity only, never by similarity.
func TestRuntimeClassDoesNotMasqueradeAsCI(t *testing.T) {
	oldRuntime := runtimeHostClass
	runtimeHostClass = func() (e2ehost.CPUHostClass, error) {
		return e2ehost.CPUHostClass{OS: "linux", Arch: "amd64", LogicalCPUs: 4}, nil
	}
	t.Cleanup(func() { runtimeHostClass = oldRuntime })
	oldEnv, had := os.LookupEnv(budgetHostClassEnv)
	if err := os.Unsetenv(budgetHostClassEnv); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if had {
			_ = os.Setenv(budgetHostClassEnv, oldEnv)
		}
	})

	if got := resolveHostClass(os.Getenv); got != "linux-amd64-4cpu" {
		t.Fatalf("runtime-derived class = %q, want linux-amd64-4cpu", got)
	}

	ledgerPath, timingsPath := writeFixture(t, ciInternalCLILedger,
		`{"Action":"pass","Package":"wefthq.dev/weft/internal/cli","Elapsed":1}`+"\n")
	var stdout, stderr bytes.Buffer
	code := run([]string{"--ledger", ledgerPath, "--timings", timingsPath}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "UNBUDGETED internal/cli on linux-amd64-4cpu") {
		t.Fatalf("linux runtime class did not report unbudgeted: %q", stdout.String())
	}
	if strings.Contains(stdout.String(), "max_gate_wall_seconds=750s") {
		t.Fatalf("linux runtime class picked up the CI entry: %q", stdout.String())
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

// TestDuplicateTimingTakesMax proves a package recorded more than once (a rerun,
// or the same package in both legs) keeps its largest Elapsed: the budget is
// enforced against the worst observed cost, not the last record, in either
// arrival order.
func TestDuplicateTimingTakesMax(t *testing.T) {
	const pkg = "wefthq.dev/weft/internal/daemon/dispatch"
	// m5DispatchLedger's max_gate is 420.
	for _, tc := range []struct {
		name    string
		elapsed [2]float64
	}{
		{"lower-first", [2]float64{100, 421}},
		{"higher-first", [2]float64{421, 100}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			timings := fmt.Sprintf(`{"Action":"pass","Package":%q,"Elapsed":%g}`+"\n"+
				`{"Action":"pass","Package":%q,"Elapsed":%g}`+"\n", pkg, tc.elapsed[0], pkg, tc.elapsed[1])
			code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, timings)
			if code != 1 {
				t.Fatalf("exit=%d want 1 stderr=%q stdout=%q", code, stderr, stdout)
			}
			if !strings.Contains(stdout, "421") {
				t.Fatalf("report did not enforce the maximum 421: %q", stdout)
			}
		})
	}
}

// m4RemediationFixture is a synthetic, non-ID remediation string.
const m4RemediationFixture = "cut internal/cli test cost before raising the budget"

// m4InternalCLILedger is the committed over-budget m4 entry as a fixture: the
// package timed out at 601.097 s against its 420 s budget, and the entry names
// the remediation text that must appear in the gate's report.
const m4InternalCLILedger = `{
  "comment": ["m4 over budget"],
  "entries": [
    {
      "package": "internal/cli",
      "host_class": "m4",
      "timeout_seconds": 600,
      "measured_alone_wall_seconds": 364,
      "measured_gate_wall_seconds": 601.097,
      "max_alone_wall_seconds": 300,
      "max_gate_wall_seconds": 420,
      "GOMAXPROCS": 16,
      "gate_gomaxprocs": 7,
      "measurement_command": "go test -count=1 -json ./internal/cli",
      "over_budget": true,
      "timed_out": true,
      "remediation": "` + m4RemediationFixture + `",
      "evidence": ["gate job fixture: 601.097 (FAIL, timed out)"]
    }
  ]
}`

// TestOverBudgetM4ReportedWithRemediation proves a recorded overrun is not
// hidden: an m4 internal/cli fail at 601 s produces a failure naming the
// package, its cost, and the remediation text.
func TestOverBudgetM4ReportedWithRemediation(t *testing.T) {
	timings := `{"Action":"fail","Package":"wefthq.dev/weft/internal/cli","Elapsed":601}` + "\n"
	code, stdout, stderr := runFixture(t, "m4", m4InternalCLILedger, timings)
	if code != 1 {
		t.Fatalf("exit=%d want 1 stderr=%q stdout=%q", code, stderr, stdout)
	}
	for _, want := range []string{"internal/cli", "601", m4RemediationFixture} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("over-budget report missing %q: %q", want, stdout)
		}
	}
}

// TestOverBudgetWithoutRemediationRefused proves a known overrun cannot be
// recorded silently: an entry whose measured gate exceeds its budget must name
// a remediation string.
func TestOverBudgetWithoutRemediationRefused(t *testing.T) {
	ledger := `{
  "comment": ["x"],
  "entries": [
    {"package":"internal/cli","host_class":"m4","timeout_seconds":600,"measured_alone_wall_seconds":364,"measured_gate_wall_seconds":601.097,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"GOMAXPROCS":16,"gate_gomaxprocs":7,"measurement_command":"go test ./internal/cli","over_budget":true,"evidence":["job"]}
  ]
}`
	timings := `{"Action":"fail","Package":"wefthq.dev/weft/internal/cli","Elapsed":601}` + "\n"
	code, _, stderr := runFixture(t, "m4", ledger, timings)
	if code != 2 {
		t.Fatalf("exit=%d want 2 stderr=%q", code, stderr)
	}
	if !strings.Contains(stderr, "remediation") {
		t.Fatalf("refusal did not name the missing remediation: %q", stderr)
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
		if e.Package == "internal/cli" && e.HostClass == "m5" {
			t.Fatal("internal/cli's maintainer entry must wait for the supervisor")
		}
	}
}

// TestCommittedLedgerBasesMatchSources validates the recorded timeout bases
// against the sources that set them: the CI class against ci-check's exports,
// and the m5/m4 maintainer classes against the Makefile's default. It also
// pins the per-class evidence shape (CI is measured-gate-only, maintainers
// carry alone measurements, measured m5 gates cite both runs, and an
// over-budget m4 entry names its remediation task).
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
			if e.GOMAXPROCS != nil {
				t.Errorf("CI entry %s must not guess GOMAXPROCS", e.Package)
			}
			if len(e.Measurements) == 0 {
				t.Errorf("CI entry %s must carry the per-run measurements", e.Package)
				continue
			}
			highest := 0.0
			for _, m := range e.Measurements {
				if m.Run == "" || m.Attempt < 1 || m.Head == "" || m.GateWallSeconds <= 0 {
					t.Errorf("CI entry %s has an incomplete measurement: %+v", e.Package, m)
				}
				highest = math.Max(highest, m.GateWallSeconds)
			}
			if *e.MeasuredGateWallSeconds != highest {
				t.Errorf("CI entry %s measured_gate=%g, want the highest measurement %g", e.Package, *e.MeasuredGateWallSeconds, highest)
			}
			if want := measuredBudget(highest); *e.MaxGateWallSeconds != want {
				t.Errorf("CI entry %s max_gate=%d, want measured budget %d", e.Package, *e.MaxGateWallSeconds, want)
			}
			if ceiling := *e.TimeoutSeconds * 7 / 10; *e.MaxGateWallSeconds > ceiling {
				t.Errorf("CI entry %s max_gate=%d exceeds the class ceiling %d", e.Package, *e.MaxGateWallSeconds, ceiling)
			}
		case "m5":
			if *e.TimeoutSeconds != int64(m5Timeout/time.Second) {
				t.Errorf("m5 entry %s basis=%ds, want Makefile default %s", e.Package, *e.TimeoutSeconds, m5Timeout)
			}
			if err := checkM5Evidence(e); err != nil {
				t.Errorf("m5 entry %s: %v", e.Package, err)
			}
		case "m4":
			if *e.TimeoutSeconds != int64(m5Timeout/time.Second) {
				t.Errorf("m4 entry %s basis=%ds, want Makefile default %s", e.Package, *e.TimeoutSeconds, m5Timeout)
			}
			if *e.MaxAloneWallSeconds != 300 || *e.MaxGateWallSeconds != 420 {
				t.Errorf("m4 entry %s budgets=%d/%d, want 300/420", e.Package, *e.MaxAloneWallSeconds, *e.MaxGateWallSeconds)
			}
			if e.MeasuredAloneWallSeconds == nil || e.MeasuredGateWallSeconds == nil {
				t.Errorf("m4 entry %s must carry both measurements", e.Package)
			}
			if e.GOMAXPROCS == nil || e.GateGOMAXPROCS == nil {
				t.Errorf("m4 entry %s must record logical CPUs and the gate GOMAXPROCS", e.Package)
			}
			if len(e.Evidence) == 0 {
				t.Errorf("m4 entry %s must cite the vmq jobs in evidence", e.Package)
			}
			if e.MeasuredGateWallSeconds != nil && *e.MeasuredGateWallSeconds > float64(*e.MaxGateWallSeconds) && e.Remediation == "" {
				t.Errorf("m4 over-budget entry %s must name a remediation", e.Package)
			}
		default:
			t.Errorf("unexpected host class %q", e.HostClass)
		}
	}
	ciPackages := map[string]bool{}
	seenInternalCLIM4 := false
	for _, e := range l.Entries {
		if e.HostClass == ciLabel {
			ciPackages[e.Package] = true
		}
		if e.Package == "internal/cli" && e.HostClass == "m4" {
			seenInternalCLIM4 = true
		}
	}
	for _, pkg := range cliFamilyPackages {
		if !ciPackages[pkg] {
			t.Errorf("%s must have a measured CI entry", pkg)
		}
	}
	if !ciPackages["internal/cli"] {
		t.Error("internal/cli must have a CI entry from the cited runs")
	}
	if !seenInternalCLIM4 {
		t.Error("internal/cli must have the over-budget m4 entry")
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

const dispatchImport = "wefthq.dev/weft/internal/daemon/dispatch"

func requestedMarker(pkg string) string {
	return fmt.Sprintf(`{"Action":"requested","Package":%q}`, pkg) + "\n"
}

// TestRequestedWithWallUnderBudgetOK proves the strict requested path still
// performs the ordinary budget comparison when a wall record exists.
func TestRequestedWithWallUnderBudgetOK(t *testing.T) {
	timings := requestedMarker(dispatchImport) + dispatchTiming
	code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, timings)
	if code != 0 {
		t.Fatalf("exit=%d want 0; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "OK internal/daemon/dispatch") {
		t.Fatalf("requested package with wall not budgeted: %q", stdout)
	}
}

// TestRequestedWithWallOverBudgetFails proves a requested package with a wall
// record over budget fails as before.
func TestRequestedWithWallOverBudgetFails(t *testing.T) {
	over := fmt.Sprintf(`{"Action":"pass","Package":%q,"Elapsed":421.5}`, dispatchImport) + "\n"
	code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, requestedMarker(dispatchImport)+over)
	if code != 1 {
		t.Fatalf("exit=%d want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "421.5") {
		t.Fatalf("over-budget wall not reported: %q", stdout)
	}
}

// TestRequestedWithoutWallFailsByName is the core anti-skip rule: a package the
// shim was asked to test but that produced no wall record is a failure named,
// never a skip or a pass.
func TestRequestedWithoutWallFailsByName(t *testing.T) {
	code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, requestedMarker(dispatchImport))
	if code != 1 {
		t.Fatalf("exit=%d want 1 (failure, not a skip); stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "FAIL internal/daemon/dispatch") || !strings.Contains(stdout, "ran but produced no wall measurement") {
		t.Fatalf("requested-but-no-wall not reported by name: %q", stdout)
	}
	if strings.Contains(stdout, "SKIP") {
		t.Fatalf("requested-but-no-wall treated as skip: %q", stdout)
	}
}

// TestRequestedTruncatedTimeoutFailsByName is the same rule for a killed or
// truncated package: requested with no terminal record at all.
func TestRequestedTruncatedTimeoutFailsByName(t *testing.T) {
	code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, requestedMarker(dispatchImport))
	if code != 1 {
		t.Fatalf("exit=%d want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "FAIL internal/daemon/dispatch") {
		t.Fatalf("truncated requested package not named: %q", stdout)
	}
}

// TestRequestedBuildFailedFailsByName proves a requested package whose build
// failed (a fail record with no wall) is reported with its reason.
func TestRequestedBuildFailedFailsByName(t *testing.T) {
	record := fmt.Sprintf(`{"Action":"fail","Package":%q,"Reason":"build failed"}`, dispatchImport) + "\n"
	code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, requestedMarker(dispatchImport)+record)
	if code != 1 {
		t.Fatalf("exit=%d want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "FAIL internal/daemon/dispatch") || !strings.Contains(stdout, "build failed") {
		t.Fatalf("build-failed reason missing: %q", stdout)
	}
}

// TestRequestedCachedFailsByName proves a requested cached pass carries no wall
// measurement and is therefore a failure, never a 0 s pass.
func TestRequestedCachedFailsByName(t *testing.T) {
	record := fmt.Sprintf(`{"Action":"pass","Package":%q,"Cached":true}`, dispatchImport) + "\n"
	code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, requestedMarker(dispatchImport)+record)
	if code != 1 {
		t.Fatalf("exit=%d want 1; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "FAIL internal/daemon/dispatch") || !strings.Contains(stdout, "cached") {
		t.Fatalf("cached requested package not reported as a failure: %q", stdout)
	}
}

// TestRequestedNoTestFilesIsLedgerError proves a budgeted package that `go
// test` reports as having no test files is a ledger error, not a skip: the
// ledger claims it should be tested.
func TestRequestedNoTestFilesIsLedgerError(t *testing.T) {
	record := fmt.Sprintf(`{"Action":"notest","Package":%q}`, dispatchImport) + "\n"
	code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, requestedMarker(dispatchImport)+record)
	if code != 2 {
		t.Fatalf("exit=%d want 2 (ledger error); stdout=%q stderr=%q", code, stdout, stderr)
	}
	combined := stdout + stderr
	if !strings.Contains(combined, "internal/daemon/dispatch") || !strings.Contains(combined, "no test files") {
		t.Fatalf("ledger error not named: stdout=%q stderr=%q", stdout, stderr)
	}
}

// TestRecordedButNotRequestedSkips proves a wall record for a package the shim
// was not asked to run is a path-filtered skip, even in requested-strict mode.
func TestRecordedButNotRequestedSkips(t *testing.T) {
	timings := requestedMarker("wefthq.dev/weft/internal/cli") + dispatchTiming
	code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, timings)
	if code != 0 {
		t.Fatalf("exit=%d want 0; stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "SKIP internal/daemon/dispatch") {
		t.Fatalf("unrequested recorded package not skipped: %q", stdout)
	}
}

var cliFamilyPackages = []string{"internal/cli/enrolltest", "internal/cli/recoverytest"}

// A timing marker does not create a budget. Until the first gate measurements
// exist, a new package is silent, even when explicitly requested.
func TestCLIAbsentBudget(t *testing.T) {
	for _, pkg := range cliFamilyPackages {
		full := "wefthq.dev/weft/" + pkg
		timing := requestedMarker(full) + strings.ReplaceAll(dispatchTiming, "wefthq.dev/weft/internal/daemon/dispatch", full)
		code, stdout, stderr := runFixture(t, "m5", m5DispatchLedger, timing)
		if code != 0 || strings.Contains(stdout+stderr, pkg) {
			t.Fatalf("unrecorded package %s: code=%d stdout=%q stderr=%q", pkg, code, stdout, stderr)
		}
		other := strings.ReplaceAll(m5DispatchLedger, "internal/daemon/dispatch", pkg)
		code, stdout, stderr = runFixture(t, "other", other, timing)
		if code != 0 || !strings.Contains(stdout, "UNBUDGETED "+pkg+" on other") {
			t.Fatalf("missing class: code=%d stdout=%q stderr=%q", code, stdout, stderr)
		}
	}
}

// Committed maintainer rows can start with an isolated baseline. Once a
// gate wall is recorded, keep both runs attributable independently.
func checkM5Evidence(e entry) error {
	if e.MeasuredAloneWallSeconds == nil || *e.MeasuredAloneWallSeconds <= 0 || strings.TrimSpace(e.MeasurementCommand) == "" || e.GOMAXPROCS == nil || *e.GOMAXPROCS <= 0 {
		return fmt.Errorf("missing standalone measurement, command or CPU count")
	}
	if len(e.Measurements) != 0 {
		return fmt.Errorf("unexpected CI measurements")
	}
	var alone, gate string
	for _, citation := range e.Evidence {
		fields := strings.Fields(citation)
		if len(fields) < 2 {
			return fmt.Errorf("incomplete run citation %q", citation)
		}
		switch fields[0] {
		case "alone":
			alone = fields[1]
		case "gate":
			gate = fields[1]
		default:
			return fmt.Errorf("unknown run kind %q", fields[0])
		}
	}
	if e.MeasuredGateWallSeconds == nil {
		if e.GateGOMAXPROCS != nil || gate != "" {
			return fmt.Errorf("gate metadata without a wall")
		}
		return nil
	}
	if *e.MeasuredGateWallSeconds <= 0 || e.GateGOMAXPROCS == nil || *e.GateGOMAXPROCS <= 0 || *e.GateGOMAXPROCS > *e.GOMAXPROCS {
		return fmt.Errorf("invalid gate wall or gate CPU count")
	}
	if alone == "" || gate == "" || alone == gate {
		return fmt.Errorf("need distinct alone and gate run citations")
	}
	return nil
}

func TestCommittedM5Evidence(t *testing.T) {
	wall, zero, cpus, limit := 12.3, 0.0, 18, 8
	baseline := entry{MeasuredAloneWallSeconds: &wall, MeasurementCommand: "go test ./example", GOMAXPROCS: &cpus}
	measured := baseline
	measured.MeasuredGateWallSeconds = &wall
	measured.GateGOMAXPROCS = &limit
	measured.Evidence = []string{"alone run1", "gate run2"}
	for _, e := range []entry{baseline, measured} {
		if err := checkM5Evidence(e); err != nil {
			t.Fatal(err)
		}
	}
	for name, change := range map[string]func(*entry){
		"missing alone":          func(e *entry) { e.MeasuredAloneWallSeconds = nil },
		"zero alone":             func(e *entry) { e.MeasuredAloneWallSeconds = &zero },
		"blank command":          func(e *entry) { e.MeasurementCommand = " " },
		"no CPUs":                func(e *entry) { e.GOMAXPROCS = nil },
		"no gate CPUs":           func(e *entry) { e.GateGOMAXPROCS = nil },
		"too many CPUs":          func(e *entry) { e.GOMAXPROCS, e.GateGOMAXPROCS = &limit, &cpus },
		"zero gate":              func(e *entry) { e.MeasuredGateWallSeconds = &zero },
		"orphan gate":            func(e *entry) { e.MeasuredGateWallSeconds = nil; e.GateGOMAXPROCS = nil },
		"missing gate evidence":  func(e *entry) { e.Evidence = e.Evidence[:1] },
		"missing alone evidence": func(e *entry) { e.Evidence = e.Evidence[1:] },
		"blank id":               func(e *entry) { e.Evidence = []string{"alone run1", "gate "} },
		"same id":                func(e *entry) { e.Evidence = []string{"alone run1", "gate run1"} },
		"CI formula":             func(e *entry) { e.Measurements = []measurement{{}} },
	} {
		t.Run(name, func(t *testing.T) {
			e := measured
			change(&e)
			if checkM5Evidence(e) == nil {
				t.Fatal("accepted incomplete evidence")
			}
		})
	}
}
