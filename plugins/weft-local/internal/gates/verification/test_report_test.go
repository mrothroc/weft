package verification

import (
	"strings"
	"testing"
)

func TestFailureComparisonDiagnosticOwnership(t *testing.T) {
	const log = `=== RUN   TestParent
=== RUN   TestParent/one
=== PAUSE TestParent/one
=== RUN   TestParent/two
=== PAUSE TestParent/two
=== CONT  TestParent/one
    one_test.go:9: first
=== CONT  TestParent/two
    two_test.go:8: second
=== NAME  TestParent/one
    one_test.go:10: later assertion
=== NAME  TestParent
    cleanup_test.go:2: cleanup error
--- FAIL: TestParent (0.01s)
    --- FAIL: TestParent/two (0.00s)
    --- FAIL: TestParent/one (0.00s)
FAIL	example.org/pkg	0.03s
`
	base := goTestReport(strings.ReplaceAll(log, "\n", "\r\n"), "")
	head := goTestReport(strings.Replace(log, "later assertion", "different assertion", 1), "")
	shared, newFailures, _ := head.compare(base, "test")
	if head.incomplete || base.incomplete || len(shared) != 2 || len(newFailures) != 1 {
		t.Fatalf("reports: %+v %+v", head, base)
	}
	requireComparisonFinding(t, newFailures[0], "CRITICAL", "correctness", "AUTO_FIX", "TestParent/one", "first", "different assertion")
	if strings.Contains(newFailures[0].Message, "second") || strings.Contains(newFailures[0].Message, "cleanup error") {
		t.Fatal("borrowed another test's output")
	}
}

func TestFailureComparisonRequiresCompleteDiagnostic(t *testing.T) {
	const prefix = "=== RUN   TestOne\n"
	const end = "--- FAIL: TestOne (0.00s)\nFAIL\texample.org/pkg\t0.01s\n"
	long := prefix + "    one_test.go:1: " + strings.Repeat("x", 3000) + "\n"
	for _, tc := range []struct{ name, base, head string }{
		{"no diagnostic", prefix + end, prefix + end},
		{"late difference", long + "    one_test.go:2: old\n" + end, long + "    one_test.go:2: new\n" + end},
		{"extra occurrence", long + end, long + end + long + end},
		{"setup", "FAIL\texample.org/pkg [setup failed]\n", "FAIL\texample.org/pkg [setup failed]\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, unmatched, _ := goTestReport(tc.head, "").compare(goTestReport(tc.base, ""), "test")
			if len(unmatched) != 1 {
				t.Fatalf("want one unmatched failure, got %+v", unmatched)
			}
		})
	}
	if !goTestReport(long+end+prefix, "").incomplete {
		t.Fatal("missing package summary went undetected")
	}
	panicReport := goTestReport(prefix+"--- FAIL: TestOne (0.00s)\npanic: real error\nFAIL\texample.org/pkg\t0.01s\n", "")
	_, unmatched, _ := panicReport.compare(testReport{}, "test")
	if !panicReport.incomplete || len(unmatched) != 1 || !strings.Contains(unmatched[0].Message, "panic: real error") {
		t.Fatalf("lost panic: %+v", panicReport)
	}
}

func TestIncompleteReportKeepsAssertionAfterNoisyPreamble(t *testing.T) {
	output := strings.Repeat("passing chatter\n", 500) + "=== RUN   TestLate\n    late_test.go:12: actual error\n--- FAIL: TestLate (0.01s)\n"
	report := goTestReport(output, strings.Repeat("build notice\n", 500))
	shared, unmatched, _ := report.compare(report, "test")
	if !report.incomplete || len(shared) != 0 || len(unmatched) != 1 {
		t.Fatalf("unexpected comparison %+v", report)
	}
	requireComparisonFinding(t, unmatched[0], "CRITICAL", "correctness", "AUTO_FIX", "TestLate", "late_test.go:12: actual error")
}

func TestFailureFindingKeepsAssertionBeforeCleanupLog(t *testing.T) {
	output := "=== RUN   TestOne\n    one_test.go:3: " + strings.Repeat("setup ", 500) +
		"\n    one_test.go:4: wanted one\n    one_test.go:5: cleanup finished\n--- FAIL: TestOne (0.00s)\nFAIL\texample.org/pkg\t0.01s\n"
	_, unmatched, _ := goTestReport(output, "").compare(testReport{}, "test")
	if len(unmatched) != 1 {
		t.Fatalf("want one unmatched failure, got %+v", unmatched)
	}
	requireComparisonFinding(t, unmatched[0], "CRITICAL", "correctness", "AUTO_FIX", "wanted one", "cleanup finished")
	if strings.Contains(unmatched[0].Message, "setup ") {
		t.Fatal("oversized setup log displaced the assertion")
	}
}

func TestGoTestReportIgnoresLoggedFailLinesOfPassingPackage(t *testing.T) {
	const output = `=== RUN   TestConformance
    external_module_test.go:21: --- FAIL: TestConformance/fault-injected (0.00s)
    --- FAIL: TestConformance/fault-injected (0.00s)
--- PASS: TestConformance (0.02s)
ok  	example.org/conformancetest	0.03s
`
	report := goTestReport(output, "")
	if report.incomplete {
		t.Fatalf("logged FAIL lines marked passing package incomplete: %+v", report)
	}
	if len(report.failures) != 0 {
		t.Fatalf("logged FAIL lines became package failures: %+v", report.failures)
	}
	if _, ok := report.packages["example.org/conformancetest"]; !ok {
		t.Fatalf("passing package summary was not recorded: %+v", report.packages)
	}
}

func TestGoTestReportReportsRealFailureAlongsideLoggedFailLines(t *testing.T) {
	const output = `=== RUN   TestConformance
    --- FAIL: TestConformance/fault-injected (0.00s)
--- PASS: TestConformance (0.02s)
ok  	example.org/conformancetest	0.03s
=== RUN   TestRealFailure
    real_test.go:9: actual failure
--- FAIL: TestRealFailure (0.01s)
FAIL	example.org/real	0.04s
`
	report := goTestReport(output, "")
	if report.incomplete {
		t.Fatalf("passing package was marked incomplete: %+v", report)
	}
	failure := testFailure{pkg: "example.org/real", test: "TestRealFailure", detail: "    real_test.go:9: actual failure"}
	if count := report.failures[failure]; count != 1 {
		t.Fatalf("want real package failure, got %+v", report.failures)
	}
	if count := report.failures[testFailure{pkg: "example.org/conformancetest", test: "TestConformance/fault-injected", detail: "--- FAIL: TestConformance/fault-injected (0.00s)"}]; count != 0 {
		t.Fatalf("logged failure from passing package was reported: %+v", report.failures)
	}
}

func TestGoTestReportScopesLoggedFailLinesToPassingPackage(t *testing.T) {
	const preamble = `    --- FAIL: TestPreamble (0.00s)
=== RUN   TestConformance
    --- FAIL: TestConformance/fault-injected (0.00s)
--- PASS: TestConformance (0.02s)
ok  	example.org/conformancetest	0.03s
`
	if report := goTestReport(preamble, ""); !report.incomplete {
		t.Fatalf("failure line before the package event was suppressed: %+v", report)
	}

	const failing = `=== RUN   TestParent
=== RUN   TestParent/child
    child_test.go:7: child broke
--- FAIL: TestParent (0.01s)
    --- FAIL: TestParent/child (0.00s)
FAIL	example.org/failing	0.02s
`
	report := goTestReport(failing, "")
	if report.incomplete {
		t.Fatalf("complete failing package report was marked incomplete: %+v", report)
	}
	if count := report.failures[testFailure{pkg: "example.org/failing", test: "TestParent/child", detail: "    child_test.go:7: child broke"}]; count != 1 {
		t.Fatalf("indented subtest failure in failing package was lost: %+v", report.failures)
	}
	const loggedOnly = `=== RUN   TestParent
    --- FAIL: TestParent/child (0.00s)
--- PASS: TestParent (0.01s)
ok  	example.org/passing	0.02s
`
	if report := goTestReport(loggedOnly, ""); report.incomplete || len(report.failures) != 0 {
		t.Fatalf("indented logged failure in passing package was not suppressed: %+v", report)
	}
}
