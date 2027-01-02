package cliexec

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/cli/dispatchtext"
	"wefthq.dev/weft/internal/redaction"
)

func crashDiagnostic(t *testing.T, stderr, stdout string) executor.FailureDiagnostic {
	t.Helper()
	event := (&CLIExecutor{}).exitFailure("fixture", NewDiagnostic("fixture", ""), execproc.Result{
		Class: execproc.ExitError, ExitCode: 7, Err: errors.New("exit status 7"), Stderr: stderr, Stdout: stdout,
	})
	var exit *executor.EngineExitError
	if !errors.As(event.Err, &exit) || exit.Diagnostic.Reason != executor.EscalationReasonEngineCrash || !exit.LegacyRetry {
		t.Fatal("expected typed crash with legacy retry")
	}
	return exit.Diagnostic
}

func TestEngineCrashLineKeepsErrorBeforeWarning(t *testing.T) {
	d := crashDiagnostic(t, "request rejected\nWarning: custom model\n", "private answer")
	if dispatchtext.EngineFailureLine(d) != `engine_failure reason="ENGINE_CRASH" stderr_tail="exit=7 request rejected | Warning: custom model" stderr_truncated=false`+"\n" {
		t.Fatalf("unexpected diagnostic %+v", d)
	}
}

func TestEngineCrashLineEmptyStderrUsesStdout(t *testing.T) {
	for _, stderr := range []string{"", " \r\n\t"} {
		if d := crashDiagnostic(t, stderr, "first\nrejection\n"); d.Message != "exit=7 stdout: first | rejection" || d.MessageTruncated {
			t.Fatal(d)
		}
	}
	if d := crashDiagnostic(t, "", ""); d.Message != "exit=7" {
		t.Fatal(d)
	}
}

func TestEngineCrashLineWarningsOnlyUsesStdout(t *testing.T) {
	warnings := " WARN: first\r\n\nwArNiNg: second\n"
	if d := crashDiagnostic(t, warnings, "rejected"); d.Message != "exit=7 WARN: first | wArNiNg: second | stdout: rejected" || d.MessageTruncated {
		t.Fatal(d)
	}
	for _, stderr := range []string{"error: warning: text", "fatal\n" + strings.Repeat(warnings, 3), "fatal\nWarning: " + strings.Repeat("a", 5000)} {
		if d := crashDiagnostic(t, stderr, "private answer"); strings.Contains(d.Message, "private answer") {
			t.Fatal("substantive stderr exposed stdout")
		}
	}
}

func TestEngineCrashLineBounds(t *testing.T) {
	for _, tc := range []struct{ stderr, stdout, want string }{
		{"1\n2\n3\n4\n5", "", "exit=7 2 | 3 | 4 | 5"},
		{"", "1\n2\n3\n4\n5", "exit=7 stdout: 2 | 3 | 4 | 5"},
		{"Warning: " + strings.Repeat("a", 5000), strings.Repeat("b", 513), "exit=7 " + strings.Repeat("a", 2048) + " | stdout: " + strings.Repeat("b", 512)},
		{"", strings.Repeat("界", 171), "exit=7 stdout: " + strings.Repeat("界", 170)},
	} {
		d := crashDiagnostic(t, tc.stderr, tc.stdout)
		if !d.MessageTruncated || d.Message != tc.want || !utf8.ValidString(d.Message) {
			t.Errorf("unexpected truncation=%t bytes=%d", d.MessageTruncated, len(d.Message))
		}
	}
}

func TestEngineCrashLineRedactsBothStreams(t *testing.T) {
	t.Setenv("WEFT_API_KEY", "Y-overlapping-inventory-credential")
	key := "sk-" + strings.Repeat("X", 24)
	other := "sk-" + strings.Repeat("Y", 24)
	d := crashDiagnostic(t, "Warning: "+key, "rejected "+other)
	if d.Message != "exit=7 Warning: "+redaction.Marker+" | stdout: rejected "+redaction.Marker {
		t.Fatal("missing safe text or redaction")
	}
	secret := "fixture-inventory-value-sensitive-ending"
	t.Setenv("WEFT_API_KEY", secret)
	d = crashDiagnostic(t, "", secret+strings.Repeat("a", 498))
	if !strings.Contains(d.Message, redaction.Marker) || strings.Contains(d.Message, "ending") {
		t.Fatal("stdout clipped before masking")
	}
	t.Setenv("WEFT_API_KEY", strings.Repeat("v", redaction.MaxSecretBytes+1))
	if d := crashDiagnostic(t, "private", "private"); d.Message != "exit=7 "+redaction.DiagnosticUnavailable {
		t.Fatal("unsafe inventory fallback")
	}
}

func TestEngineCrashLinePreservesClassification(t *testing.T) {
	for _, class := range []string{"", executor.EngineRateLimited, executor.EngineUnauthenticated} {
		calls := 0
		cli := CLIExecutor{ClassifyExit: func(stdout, stderr string) string {
			calls++
			if stdout != "denied" || stderr != "Warning: notice" {
				t.Error("unexpected classifier inputs")
			}
			return class
		}}
		result := execproc.Result{Class: execproc.ExitError, ExitCode: 1, Err: errors.New("exit status 1"), Stderr: "Warning: notice\n", Stdout: "denied"}
		event := cli.exitFailure("task", NewDiagnostic("fixture", ""), result)
		var exit *executor.EngineExitError
		if calls != 1 || !errors.As(event.Err, &exit) || exit.LegacyRetry || !strings.Contains(exit.Summary, "stdout (tail): denied") {
			t.Fatal("changed classification or retry semantics")
		}
		want := executor.FailureDiagnostic{Reason: class, Message: "Warning: notice"}
		if class == "" {
			want.Reason = executor.EscalationReasonEngineCrash
			want.Message = "exit=1 Warning: notice | stdout: denied"
		}
		if exit.Diagnostic != want {
			t.Fatal(exit.Diagnostic)
		}
	}
	for _, tc := range []struct {
		status int
		prefix string
	}{{0, "exit=0 "}, {-1, "exit=unknown (-1) "}} {
		code := executor.EvidenceUnavailable
		result := execproc.Result{ExitCode: tc.status, Stderr: strings.Repeat("x", executor.FailureMessageLimit) + "END"}
		exit, _ := BuildEngineExit(NewDiagnostic("fixture", ""), result, executor.EscalationReasonEngineCrash, code, false)
		d := exit.Diagnostic
		if !strings.HasPrefix(d.Message, tc.prefix) || !strings.HasSuffix(d.Message, "END") || !d.MessageTruncated || len(code+": "+d.Message) != executor.FailureMessageLimit {
			t.Fatal("status or tail lost under evidence prefix")
		}
	}
}

func TestEngineCrashLineFraming(t *testing.T) {
	d := crashDiagnostic(t, "bad\xff\t\"input\"\x1b", "")
	if d.Message != "exit=7 bad? \"input\" " || strings.Count(dispatchtext.EngineFailureLine(d), "\n") != 1 {
		t.Fatal(d)
	}
	for _, n := range []int{512, 513} {
		d := crashDiagnostic(t, "", strings.Repeat("a", n))
		if d.MessageTruncated != (n > 512) || len(d.Message) != len("exit=7 stdout: ")+512 {
			t.Fatal("wrong stdout boundary")
		}
	}
}
