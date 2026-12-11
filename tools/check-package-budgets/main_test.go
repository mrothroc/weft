package main

import (
	"bytes"
	"os"
	"path/filepath"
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

const underBudgetLedger = `{
  "comment": ["max_alone_wall_seconds is the audit baseline; max_gate_wall_seconds is enforced by make check."],
  "entries": [
    {
      "package": "internal/daemon/dispatch",
      "measured_alone_wall_seconds": 41.0,
      "measured_gate_wall_seconds": 45.6,
      "max_alone_wall_seconds": 300,
      "max_gate_wall_seconds": 420,
      "GOMAXPROCS": 3,
      "host_class": "m5",
      "measurement_command": "go test -count=1 -json ./internal/daemon/dispatch"
    }
  ]
}`

const underBudgetTimings = `{"Action":"pass","Package":"wefthq.dev/weft/internal/daemon/dispatch","Elapsed":45.6}` + "\n"

func runArgs(t *testing.T, ledger, timings, timeout string) (int, string, string) {
	t.Helper()
	ledgerPath, timingsPath := writeFixture(t, ledger, timings)
	var stdout, stderr bytes.Buffer
	code := run([]string{
		"--ledger", ledgerPath,
		"--timings", timingsPath,
		"--go-test-timeout", timeout,
	}, &stdout, &stderr)
	return code, stdout.String(), stderr.String()
}

// TestBudgetDiscrimination is the core contract: an under-budget package
// passes, an over-budget package fails and names the package and its cost.
func TestBudgetDiscrimination(t *testing.T) {
	// Under budget: exit 0, and the report names the package.
	code, stdout, stderr := runArgs(t, underBudgetLedger, underBudgetTimings, "10m")
	if code != 0 {
		t.Fatalf("under budget: exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "internal/daemon/dispatch") {
		t.Fatalf("under budget: report did not name the package: %q", stdout)
	}

	// Over budget: exit 1, names package and both measured cost and budget.
	over := "{\"Action\":\"pass\",\"Package\":\"wefthq.dev/weft/internal/daemon/dispatch\",\"Elapsed\":421.5}\n"
	code, stdout, stderr = runArgs(t, underBudgetLedger, over, "10m")
	if code != 1 {
		t.Fatalf("over budget: exit=%d want 1 stderr=%q stdout=%q", code, stderr, stdout)
	}
	for _, want := range []string{"internal/daemon/dispatch", "421.5", "420"} {
		if !strings.Contains(stdout, want) {
			t.Fatalf("over budget: report missing %q: %q", want, stdout)
		}
	}
}

// TestCouldNotEvaluate covers every unreadable-input branch: missing and empty
// ledger and timing files, malformed JSON, missing fields, derivation drift,
// and an unparsable timeout.
func TestCouldNotEvaluate(t *testing.T) {
	cases := []struct {
		name    string
		ledger  string
		timings string
		timeout string
	}{
		{"missing ledger", "", underBudgetTimings, "10m"},
		{"empty ledger", "", underBudgetTimings, "10m"},
		{"missing timings", underBudgetLedger, "", "10m"},
		{"empty timings", underBudgetLedger, "\n", "10m"},
		{"malformed ledger", `{`, underBudgetTimings, "10m"},
		{"malformed timings", underBudgetLedger, "not json\n", "10m"},
		{"unparsable timeout", underBudgetLedger, underBudgetTimings, "ten minutes"},
		{"zero timeout", underBudgetLedger, underBudgetTimings, "0s"},
		{
			"max_gate drifts from timeout",
			`{"comment":["x"],"entries":[{"package":"a/b","measured_alone_wall_seconds":1,"max_alone_wall_seconds":300,"max_gate_wall_seconds":999,"GOMAXPROCS":1,"host_class":"m5","measurement_command":"go test ./a/b"}]}`,
			"{\"Action\":\"pass\",\"Package\":\"wefthq.dev/weft/a/b\",\"Elapsed\":1}\n",
			"10m",
		},
		{
			"max_alone drifts from timeout",
			`{"comment":["x"],"entries":[{"package":"a/b","measured_alone_wall_seconds":1,"max_alone_wall_seconds":111,"max_gate_wall_seconds":420,"GOMAXPROCS":1,"host_class":"m5","measurement_command":"go test ./a/b"}]}`,
			"{\"Action\":\"pass\",\"Package\":\"wefthq.dev/weft/a/b\",\"Elapsed\":1}\n",
			"10m",
		},
		{
			"no entries",
			`{"comment":["x"],"entries":[]}`,
			underBudgetTimings,
			"10m",
		},
		{
			"missing package",
			`{"comment":["x"],"entries":[{"measured_alone_wall_seconds":1,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"GOMAXPROCS":1,"host_class":"m5","measurement_command":"go test ./a/b"}]}`,
			underBudgetTimings,
			"10m",
		},
		{
			"missing GOMAXPROCS",
			`{"comment":["x"],"entries":[{"package":"a/b","measured_alone_wall_seconds":1,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"host_class":"m5","measurement_command":"go test ./a/b"}]}`,
			underBudgetTimings,
			"10m",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// The empty-ledger case needs a real empty file, not an absent one.
			ledger := tc.ledger
			if tc.name == "empty ledger" {
				ledger = ""
			}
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
			code := run([]string{
				"--ledger", ledgerPath,
				"--timings", timingsPath,
				"--go-test-timeout", tc.timeout,
			}, &stdout, &stderr)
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
    {"package":"internal/cli","measured_alone_wall_seconds":1,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"GOMAXPROCS":3,"host_class":"m5","measurement_command":"go test ./internal/cli"},
    {"package":"internal/daemon/dispatch","measured_alone_wall_seconds":1,"max_alone_wall_seconds":300,"max_gate_wall_seconds":420,"GOMAXPROCS":3,"host_class":"m5","measurement_command":"go test ./internal/daemon/dispatch"}
  ]
}`
	timings := "{\"Action\":\"pass\",\"Package\":\"wefthq.dev/weft/internal/cli\",\"Elapsed\":10}\n"

	code, stdout, stderr := runArgs(t, ledger, timings, "10m")
	if code != 0 {
		t.Fatalf("skipped package must not fail the check: exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "internal/daemon/dispatch") || !strings.Contains(stdout, "SKIP") {
		t.Fatalf("skipped package not reported by name: %q", stdout)
	}
	if strings.Contains(stdout, "OK") && strings.Contains(stdout, "internal/daemon/dispatch") {
		// The skip line must not read as a pass; OK for internal/cli is fine.
		for _, line := range strings.Split(stdout, "\n") {
			if strings.Contains(line, "internal/daemon/dispatch") && strings.Contains(line, "OK") {
				t.Fatalf("skipped package reported as pass: %q", line)
			}
		}
	}
}

// TestSkipActionIsSkipped proves a `go test -json` skip event (no test files or
// a skipped package) is treated as skipped, never as a zero-cost pass.
func TestSkipActionIsSkipped(t *testing.T) {
	timings := "{\"Action\":\"skip\",\"Package\":\"wefthq.dev/weft/internal/daemon/dispatch\",\"Elapsed\":0}\n"
	code, stdout, stderr := runArgs(t, underBudgetLedger, timings, "10m")
	if code != 0 {
		t.Fatalf("skip action must not fail: exit=%d stderr=%q", code, stderr)
	}
	if !strings.Contains(stdout, "SKIP") {
		t.Fatalf("skip action not reported as skipped: %q", stdout)
	}
}

// TestDerivedBudgets proves the 300/420 constants are derived from the timeout
// rather than trusted as hand-copied numbers: a different timeout moves both.
func TestDerivedBudgets(t *testing.T) {
	ledger := `{
  "comment": ["x"],
  "entries": [
    {"package":"internal/cli","measured_alone_wall_seconds":1,"max_alone_wall_seconds":5,"max_gate_wall_seconds":7,"GOMAXPROCS":3,"host_class":"m5","measurement_command":"go test ./internal/cli"}
  ]
}`
	// 10s -> max_alone 5, max_gate 7. A 6s pass is within budget.
	within := "{\"Action\":\"pass\",\"Package\":\"wefthq.dev/weft/internal/cli\",\"Elapsed\":6}\n"
	if code, stdout, stderr := runArgs(t, ledger, within, "10s"); code != 0 {
		t.Fatalf("10s/5s: exit=%d stdout=%q stderr=%q", code, stdout, stderr)
	}
	// 8s exceeds the derived 7s gate budget.
	exceeds := "{\"Action\":\"pass\",\"Package\":\"wefthq.dev/weft/internal/cli\",\"Elapsed\":8}\n"
	code, stdout, stderr := runArgs(t, ledger, exceeds, "10s")
	if code != 1 {
		t.Fatalf("10s/8s: exit=%d want 1 stdout=%q stderr=%q", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "internal/cli") {
		t.Fatalf("over-budget report did not name the package: %q", stdout)
	}
}

// The real ledger must satisfy the exact schema the checker enforces. This is a
// guardrail test over the committed tree, not a fixture.
func TestCommittedLedgerIsValid(t *testing.T) {
	path := filepath.Join("..", "..", "test", "package-budgets.json")
	maxAlone, maxGate := deriveBudgets(600 * time.Second)
	if maxAlone != 300 || maxGate != 420 {
		t.Fatalf("derived budgets = %d/%d, want 300/420", maxAlone, maxGate)
	}
	l, err := readLedger(path, maxAlone, maxGate)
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
