package claude

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

// measuredAuthFailureStream is the stream-json shape of a provider
// authentication rejection. The load-bearing detail is that the `error` marker
// and `is_api_error_message` ride the ASSISTANT line while `is_error` /
// `api_error_status` ride the RESULT line, so the classifier must merge the
// envelope across lines (the same shape as the measured dead-model stream in
// failure_test.go).
const measuredAuthFailureStream = `{"type":"assistant","message":{"content":[{"type":"text","text":"Not logged in"}]},"error":"authentication_failed","is_api_error_message":true}
{"type":"result","subtype":"success","is_error":true,"api_error_status":401,"result":"Not logged in"}
`

// TestClaudeClassifiedStreamFailureRetainsEngineExit is the red test for the
// in-process claude recipe. ParseOutput branches on a classified stream failure
// (RenderedFailureSignal / ClassifyStreamFailure) and emits a FailedEvent with
// no Err; eventsFromResult passed it through unchanged, so a classified claude
// failure left `weft run inspect` with no retained engine failure. The event
// must carry an *executor.EngineExitError built through cliexec.BuildEngineExit,
// with the stream classification mapped the way pi maps its provider errors.
func TestClaudeClassifiedStreamFailureRetainsEngineExit(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "claude")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\n"+
		"while IFS= read -r line; do :; done\n"+
		"cat <<'EOF'\n"+measuredAuthFailureStream+"EOF\n"+
		"echo \"fixture claude stderr diagnostic\" >&2\n"+
		"exit 1\n")

	exec := NewClaudeCodeExecutor(Config{BinaryPath: binary, Timeout: executortest.Timeout()})
	quest := &executor.Quest{Task: executor.TaskIdentity{ID: "classified-failure", Title: "Classified"}}
	events, err := exec.Execute(context.Background(), "", quest)
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}

	var failed *executor.FailedEvent
	for _, ev := range drainClaudeEvents(t, events) {
		if fe, ok := ev.(executor.FailedEvent); ok {
			f := fe
			failed = &f
		}
	}
	if failed == nil {
		t.Fatal("expected a FailedEvent for the classified stream failure")
	}

	var exit *coreexecutor.EngineExitError
	if !errors.As(failed.Err, &exit) {
		t.Fatalf("classified failure retained no engine exit: Err=%v reason=%q", failed.Err, failed.Reason)
	}
	if exit.LegacyRetry {
		t.Errorf("LegacyRetry = true, want false so FinalizeEngineExit retains the diagnostic")
	}
	if exit.Diagnostic.Reason != coreexecutor.EngineUnauthenticated {
		t.Errorf("diagnostic reason = %q, want %q", exit.Diagnostic.Reason, coreexecutor.EngineUnauthenticated)
	}
	if exit.FailureCode != coreexecutor.EvidenceProviderAuth {
		t.Errorf("failure code = %q, want %q", exit.FailureCode, coreexecutor.EvidenceProviderAuth)
	}
	if !strings.Contains(exit.Diagnostic.Message, "fixture claude stderr diagnostic") {
		t.Errorf("diagnostic message = %q, want the redacted stderr tail", exit.Diagnostic.Message)
	}
}
