package adhoclease

import (
	"encoding/json"
	"testing"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/executor/cliexec"
	"wefthq.dev/weft/internal/redaction"
)

func TestInspectEngineFailureRedactedCrashBothShapes(t *testing.T) {
	exit, _ := cliexec.BuildEngineExit(cliexec.NewDiagnostic("fixture", ""), execproc.Result{
		Class: execproc.ExitError, ExitCode: 7, Stderr: "Warning: sk-1234567890abcdefghijkl", Stdout: "rejected sk-9876543210zyxwvutsrqpo", StdoutTruncated: true,
	}, executor.EscalationReasonEngineCrash, "", false)
	want := executor.FailureDiagnostic{Reason: executor.EscalationReasonEngineCrash, Message: "exit=7 Warning: " + redaction.Marker + " | stdout: rejected " + redaction.Marker, MessageTruncated: true}
	if exit.Diagnostic != want {
		t.Fatal("expected a redacted, truncated crash")
	}
	reason := exit.Diagnostic.Reason + ": stderr_tail (truncated): " + exit.Diagnostic.Message
	command, err := json.Marshal(daemonproto.TaskAdhocCommand{Message: reason})
	if err != nil {
		t.Fatal(err)
	}
	effect := daemonproto.AdhocEffectOperation{Version: 2, Command: command}
	effect.OperationID, effect.Kind = "one", "fail"
	for name, value := range map[string]any{"local": failReport{Reason: reason}, "issued": effect} {
		t.Run(name, func(t *testing.T) {
			op, err := NewOperation("fail", value)
			if err != nil {
				t.Fatal(err)
			}
			attempt, d, err := inspectStoredFail(t, string(op.Payload))
			if err != nil || attempt != 1 || d == nil || *d != want {
				t.Fatalf("crash inspection mismatch: attempt=%d err=%v", attempt, err)
			}
		})
	}
}
