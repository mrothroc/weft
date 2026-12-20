package verification

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	execcore "wefthq.dev/weft/plugins/weft-local/internal/verification"
)

func TestVerificationEvidenceNamesFailingTests(t *testing.T) {
	const limit = 2000

	// A failing test at the end of output longer than the retained-evidence
	// limit must still be named, and the tail must be retained.
	late := "=== RUN   TestLateFailure\n" +
		"    late_test.go:42: assertion failed near the end\n" +
		"--- FAIL: TestLateFailure (0.00s)\n" +
		"FAIL\texample.org/pkg\t0.01s\n"
	lateOutput := "noise line xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\n" +
		strings.Repeat("passing chatter\n", 300) + late
	if len(lateOutput) <= limit {
		t.Fatalf("fixture output length = %d, want > %d", len(lateOutput), limit)
	}
	findings, _ := commandFindings(context.Background(), execcore.ExecResult{
		Stdout: lateOutput,
		RunErr: errors.New("exit status 1"),
	}, time.Minute, "go", []string{"test", "./..."})
	if len(findings) != 1 {
		t.Fatalf("late failure findings = %d, want 1: %+v", len(findings), findings)
	}
	if !strings.Contains(findings[0].Message, "--- FAIL: TestLateFailure") {
		t.Fatalf("evidence lost failing test name:\n%s", findings[0].Message)
	}
	if !strings.Contains(findings[0].Message, "assertion failed near the end") ||
		!strings.Contains(findings[0].Message, "FAIL\texample.org/pkg\t0.01s") {
		t.Fatalf("evidence lost output tail:\n%s", findings[0].Message)
	}
	if len(findings[0].Message) > limit+128 {
		t.Fatalf("evidence length = %d, retained output exceeds limit %d", len(findings[0].Message), limit)
	}

	// Three failing tests spread across start, middle and end must all be
	// named even when the output exceeds the limit.
	first := "--- FAIL: TestFirst (0.00s)\n"
	middle := "--- FAIL: TestMiddle (0.00s)\n"
	last := "--- FAIL: TestLast (0.00s)\n"
	spread := "=== RUN   TestFirst\n    first_test.go:1: first\n" + first +
		strings.Repeat("middle noise xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\n", 40) +
		"=== RUN   TestMiddle\n    middle_test.go:2: middle\n" + middle +
		strings.Repeat("ending noise xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\n", 40) +
		"=== RUN   TestLast\n    last_test.go:3: last\n" + last +
		"FAIL\texample.org/pkg\t0.02s\n"
	if len(spread) <= limit {
		t.Fatalf("fixture spread length = %d, want > %d", len(spread), limit)
	}
	evidence := truncateOutput(spread, limit)
	if len(evidence) > limit {
		t.Fatalf("retained evidence length = %d, want <= %d", len(evidence), limit)
	}
	for _, name := range []string{"--- FAIL: TestFirst", "--- FAIL: TestMiddle", "--- FAIL: TestLast"} {
		if !strings.Contains(evidence, name) {
			t.Fatalf("evidence missing %q:\n%s", name, evidence)
		}
	}
	if !strings.Contains(evidence, "last_test.go:3: last") || !strings.HasSuffix(strings.TrimRight(evidence, "\n"), "FAIL\texample.org/pkg\t0.02s") {
		t.Fatalf("evidence missing output tail:\n%s", evidence)
	}

	// Control: a passing run's shape is unchanged, and long passing output is
	// still bounded without changing the truncation shape.
	passing := "=== RUN   TestPass\n--- PASS: TestPass (0.00s)\nPASS\nok\texample.org/pkg\t0.01s\n"
	if got := truncateOutput(passing, limit); got != passing {
		t.Fatalf("passing evidence changed:\ngot  %q\nwant %q", got, passing)
	}
	longPassing := strings.Repeat("passing line\n", 300)
	got := truncateOutput(longPassing, limit)
	if len(got) > limit {
		t.Fatalf("long passing evidence length = %d, want <= %d", len(got), limit)
	}
	if !strings.HasPrefix(got, "passing line\n") || !strings.HasSuffix(got, "... (truncated)") {
		t.Fatalf("passing evidence shape changed: %q", got)
	}
	passFindings, blocked := commandFindings(context.Background(), execcore.ExecResult{}, time.Minute, "go", []string{"test", "./..."})
	if blocked || len(passFindings) != 0 {
		t.Fatalf("passing run produced findings: blocked=%v findings=%+v", blocked, passFindings)
	}
}
