package verification

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestComputeVerdict_AllPassed(t *testing.T) {
	r := &VerificationResult{PassCount: 3, FailCount: 0, TotalCount: 3}
	if v := ComputeVerdict(r); v != VerdictPassed {
		t.Errorf("verdict = %q, want %q", v, VerdictPassed)
	}
}

func TestComputeVerdict_AnyFailed(t *testing.T) {
	r := &VerificationResult{PassCount: 2, FailCount: 1, TotalCount: 3}
	if v := ComputeVerdict(r); v != VerdictFailed {
		t.Errorf("verdict = %q, want %q", v, VerdictFailed)
	}
}

func TestComputeVerdict_Empty(t *testing.T) {
	r := &VerificationResult{TotalCount: 0}
	if v := ComputeVerdict(r); v != VerdictPassed {
		t.Errorf("verdict = %q, want %q", v, VerdictPassed)
	}
}

func TestFormatMarkdown_Header(t *testing.T) {
	r := &VerificationResult{
		PassCount:  2,
		FailCount:  1,
		TotalCount: 3,
		Checks: []Evidence{
			{CheckType: "behavioral", Description: "echo test", Command: "echo hello", ExitCode: 0, Stdout: "hello\n", Passed: true, Duration: time.Millisecond},
			{CheckType: "structural", Description: "File exists: foo.go", Passed: true, Duration: time.Millisecond},
			{CheckType: "behavioral", Description: "failing test", Command: "false", ExitCode: 1, Stderr: "command failed", Passed: false, Duration: time.Millisecond},
		},
	}

	md := FormatMarkdown(r)
	if !strings.Contains(md, "## Verification Report") {
		t.Error("missing report header")
	}
	if !strings.Contains(md, "2/3 checks passed") {
		t.Error("missing check count summary")
	}
	if !strings.Contains(md, "command failed") {
		t.Error("missing stderr output for failed check")
	}
}

func TestFormatJSON_RoundTrip(t *testing.T) {
	r := &VerificationResult{
		PassCount:  1,
		FailCount:  0,
		TotalCount: 1,
		Checks: []Evidence{
			{CheckType: "behavioral", Description: "test", Passed: true, Duration: time.Millisecond},
		},
	}

	data, err := FormatJSON(r)
	if err != nil {
		t.Fatalf("FormatJSON: %v", err)
	}

	var parsed map[string]interface{}
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}

	if parsed["verdict"] != string(VerdictPassed) {
		t.Errorf("verdict = %v, want %q", parsed["verdict"], VerdictPassed)
	}
}
