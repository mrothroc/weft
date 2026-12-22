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
