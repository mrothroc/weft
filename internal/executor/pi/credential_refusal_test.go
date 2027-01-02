//go:build unix

package pi

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

// TestPiCredentialRefusalBeforeAnyRequest pins that pi refusing to start
// because it has no provider credential is typed as an authentication failure.
// That refusal arrives on stderr before any provider response, so without this
// classification it reached the operator as ENGINE_CRASH evidence_unavailable.
func TestPiCredentialRefusalBeforeAnyRequest(t *testing.T) {
	const unauthenticated = "ENGINE_UNAUTHENTICATED"
	for _, tc := range []struct {
		name, script, wantCode, wantReason string
	}{
		{name: "no_api_key", script: "printf 'No API key found for openrouter.\\n\\nUse /login to log into a provider via OAuth or API key.\\n' >&2\nexit 1\n", wantCode: coreexecutor.EvidenceProviderAuth, wantReason: unauthenticated},
		{name: "no_api_key_quoted", script: "printf 'No API key found for \"openrouter\"\\n' >&2\nexit 1\n", wantCode: coreexecutor.EvidenceProviderAuth, wantReason: unauthenticated},
		{name: "no_api_key_for_provider", script: "printf 'warming up\\nNo API key for provider: openrouter\\n' >&2\nexit 1\n", wantCode: coreexecutor.EvidenceProviderAuth, wantReason: unauthenticated},
		{name: "no_credentials_stored", script: "printf 'No credentials stored for \"anthropic\". Use /login first.\\n' >&2\nexit 1\n", wantCode: coreexecutor.EvidenceProviderAuth, wantReason: unauthenticated},
		{name: "no_providers_logged_in", script: "printf 'No providers logged in. Use /login first.\\n' >&2\nexit 1\n", wantCode: coreexecutor.EvidenceProviderAuth, wantReason: unauthenticated},
		{name: "unrelated_exit", script: "printf 'unexpected engine exit\\n' >&2\nexit 1\n", wantCode: coreexecutor.EvidenceUnavailable, wantReason: coreexecutor.EscalationReasonEngineCrash},
		{name: "phrase_not_line_leading", script: "printf 'tool output: No API key found for openrouter.\\n' >&2\nexit 1\n", wantCode: coreexecutor.EvidenceUnavailable, wantReason: coreexecutor.EscalationReasonEngineCrash},
		{name: "successful_run_mentioning_phrase", script: "printf 'No API key found for openrouter.\\n' >&2\n" + executortest.PiStreamScript(executortest.PiSuccess("done"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			binary := filepath.Join(t.TempDir(), "fake-pi")
			executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nwhile IFS= read -r line; do :; done\n"+tc.script)
			a := NewWorkerAdapter(WorkerConfig{Binary: binary, Timeout: executortest.Timeout(), Verbosity: coreexecutor.VerbosityQuiet})
			events, err := a.Execute(t.Context(), t.TempDir(), &executor.Quest{Task: executor.TaskIdentity{ID: "item", Description: "prompt"}})
			if err != nil {
				t.Fatal(err)
			}
			terminals := 0
			for event := range events {
				switch e := event.(type) {
				case executor.CompleteEvent:
					terminals++
					if tc.wantCode != "" {
						t.Fatalf("unexpected Complete, want %s %s", tc.wantCode, tc.wantReason)
					}
				case executor.FailedEvent:
					terminals++
					var exit *coreexecutor.EngineExitError
					if tc.wantCode == "" || !errors.As(e.Err, &exit) || exit.LegacyRetry {
						t.Fatalf("failed event = %s (%v), want %s %s", e.Reason, e.Err, tc.wantCode, tc.wantReason)
					}
					if exit.FailureCode != tc.wantCode || exit.Diagnostic.Reason != tc.wantReason || !strings.HasPrefix(e.Reason, tc.wantCode+": ") {
						t.Fatalf("classification = %s/%s (%s), want %s/%s", exit.FailureCode, exit.Diagnostic.Reason, e.Reason, tc.wantCode, tc.wantReason)
					}
				}
			}
			if terminals != 1 {
				t.Fatalf("terminal events = %d, want one", terminals)
			}
		})
	}
}
