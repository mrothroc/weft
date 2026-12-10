package cliexec

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/redaction"
)

func TestExitFailureRedactsBeforeBoundingStderr(t *testing.T) {
	const secret = "fixture-inventory-value-private-ending"
	t.Setenv("WEFT_API_KEY", secret)
	// Taking the raw tail first would cut through the registered credential.
	suffix := strings.Repeat("界", (executor.FailureMessageLimit-20)/3) + "END"
	result := execproc.Result{
		Class: execproc.ExitError, ExitCode: 7, Err: errors.New("exit status 7"),
		Stderr: strings.Repeat("earlier output ", 400) + secret + suffix,
		Stdout: secret,
	}
	cli := CLIExecutor{}
	event := cli.exitFailure("fixture", NewDiagnostic("fixture", ""), result)
	var exit *executor.EngineExitError
	if !errors.As(event.Err, &exit) {
		t.Fatal("expected a typed engine exit")
	}
	tail := exit.Diagnostic.Message
	if !exit.Diagnostic.MessageTruncated || !utf8.ValidString(tail) || len(tail) > executor.FailureMessageLimit || !strings.HasSuffix(tail, "END") {
		t.Fatal("expected a bounded, valid UTF-8 stderr tail with a truncation flag")
	}
	if !strings.Contains(tail, redaction.Marker) || strings.Contains(event.Reason, "private-ending") {
		t.Fatal("terminal diagnostic exposed a credential crossing the retention boundary")
	}
	for _, item := range event.Evidence {
		if strings.Contains(item.Content, "private-ending") {
			t.Fatal("failed event evidence exposed a credential")
		}
	}
}

func TestExitFailureSkipsRecipeForSignal(t *testing.T) {
	cli := CLIExecutor{ClassifyExit: func(_, _ string) string {
		t.Error("signal consulted the recipe")
		return executor.EngineRateLimited
	}}
	event := cli.exitFailure("fixture", NewDiagnostic("fixture", ""), execproc.Result{
		Class: execproc.ExitError, ExitCode: -1, Err: errors.New("signal: terminated"), Stderr: "rate limit",
	})
	var exit *executor.EngineExitError
	if !errors.As(event.Err, &exit) || exit.Diagnostic.Reason != executor.EscalationReasonEngineCrash || exit.LegacyRetry {
		t.Fatalf("signal did not produce a definitive engine crash: %v", event.Err)
	}
}
