package verification

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Verdict represents the overall verification outcome.
type Verdict string

const (
	VerdictPassed Verdict = "PASSED"
	VerdictFailed Verdict = "FAILED"
)

// ComputeVerdict determines the overall verdict from a VerificationResult.
func ComputeVerdict(r *VerificationResult) Verdict {
	if r.TotalCount == 0 {
		return VerdictPassed
	}
	if r.FailCount == 0 {
		return VerdictPassed
	}
	if r.PassCount == 0 {
		return VerdictFailed
	}
	return VerdictFailed
}

// FormatMarkdown produces a human-readable markdown report.
func FormatMarkdown(r *VerificationResult) string {
	var b strings.Builder
	verdict := ComputeVerdict(r)

	b.WriteString("## Verification Report\n\n")
	fmt.Fprintf(&b, "**Verdict:** %s\n", verdict)
	fmt.Fprintf(&b, "**Summary:** %d/%d checks passed\n", r.PassCount, r.TotalCount)
	if r.AdvisoryCount > 0 {
		fmt.Fprintf(&b, "**Advisory (not evaluated):** %d\n", r.AdvisoryCount)
	}
	b.WriteString("\n")

	for i, ev := range r.Checks {
		status := "PASS"
		switch {
		case ev.Advisory:
			status = "ADVISORY"
		case !ev.Passed:
			status = "FAIL"
		}
		fmt.Fprintf(&b, "### Check %d: %s [%s]\n\n", i+1, ev.Description, status)

		if ev.Command != "" {
			fmt.Fprintf(&b, "**Command:** `%s`\n", ev.Command)
			fmt.Fprintf(&b, "**Exit code:** %d\n", ev.ExitCode)
		}

		if ev.Stdout != "" {
			fmt.Fprintf(&b, "**Stdout:**\n```\n%s```\n", ev.Stdout)
		}
		if ev.Stderr != "" {
			fmt.Fprintf(&b, "**Stderr:**\n```\n%s```\n", ev.Stderr)
		}
		b.WriteString("\n")
	}

	return b.String()
}

// FormatJSON produces a machine-readable JSON report.
func FormatJSON(r *VerificationResult) ([]byte, error) {
	report := struct {
		Verdict       Verdict    `json:"verdict"`
		PassCount     int        `json:"pass_count"`
		FailCount     int        `json:"fail_count"`
		AdvisoryCount int        `json:"advisory_count"`
		TotalCount    int        `json:"total_count"`
		Checks        []Evidence `json:"checks"`
	}{
		Verdict:       ComputeVerdict(r),
		PassCount:     r.PassCount,
		FailCount:     r.FailCount,
		AdvisoryCount: r.AdvisoryCount,
		TotalCount:    r.TotalCount,
		Checks:        r.Checks,
	}
	return json.Marshal(report)
}
