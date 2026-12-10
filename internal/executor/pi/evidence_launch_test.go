//go:build unix

package pi

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestPiJSONEvidenceLaunch(t *testing.T) {
	reply := "final answer\nsecond line é"
	done := executortest.PiMessage("stop", reply, "")
	auth := executortest.PiMessage("error", "safe excerpt", "401: unauthorized")
	rate := executortest.PiMessage("error", "", "429: unavailable")
	retry := `{"type":"agent_end","willRetry":true}
{"type":"auto_retry_start","attempt":1,"maxAttempts":3,"delayMs":2000}
`
	retryEnd := `{"type":"auto_retry_end","success":false,"attempt":3}
`
	settled := executortest.PiSettled
	for _, tc := range []struct {
		name, events, after, wantText, wantCode, wantReason string
	}{
		{name: "success", events: executortest.PiMessage("toolUse", "intermediate", "") + `{"type":"message_end","message":{"role":"custom","content":"extension output"}}` + "\n" + `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"duplicated"}}` + "\n" + done + settled, wantText: reply},
		{name: "401", events: auth + `{"type":"agent_end","willRetry":false}` + "\n" + settled, wantText: "safe excerpt", wantCode: "provider_auth", wantReason: "ENGINE_UNAUTHENTICATED"},
		{name: "429", events: strings.Repeat(rate+retry, 3) + rate + retryEnd + settled, wantCode: "provider_unavailable", wantReason: coreexecutor.EngineRateLimited},
		{name: "killed", events: done, after: "kill -KILL $$\n", wantCode: "evidence_unavailable"},
		{name: "missing_settlement", events: done, wantCode: "evidence_unavailable"},
		{name: "recovered", events: rate + retry + done + `{"type":"auto_retry_end","success":true,"attempt":1}` + "\n" + settled, wantText: reply},
		{name: "length", events: executortest.PiMessage("length", reply, "") + settled, wantText: reply},
		{name: "invalid", events: done + "not-json\n" + settled, wantCode: "evidence_unavailable"},
		{name: "duplicate_reason", events: done + `{"type":"message_end","message":{"role":"assistant","stopReason":"error","stopReason":"stop"}}` + "\n" + settled, wantCode: "evidence_unavailable"},
		{name: "invalid_utf8", events: done + "{\"type\":\"\xff\"}\n" + settled, wantCode: "evidence_unavailable"},
		{name: "unknown_reason", events: done + executortest.PiMessage("future", "", "") + settled, wantCode: "evidence_unavailable"},
		{name: "unknown_error", events: done + executortest.PiMessage("error", "", "unexpected") + settled, wantCode: "evidence_unavailable"},
		{name: "zero", events: settled, wantCode: "zero_completions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stream := &invocationStream{ctx: t.Context()}
			if _, err := stream.prepareOutput(nil); err != nil {
				t.Fatal(err)
			}
			stream.transform(io.Discard, nil)
			payload := executortest.PiHeader + tc.events
			for start := 0; start < len(payload); {
				end := min(start+7, len(payload))
				_, _ = io.WriteString(stream, payload[start:end])
				start = end
			}
			_ = stream.Close()
			observation := stream.observation()
			if observation.FailureCode != tc.wantCode ||
				(observation.SuccessfulCompletions == nil) != (tc.wantCode == coreexecutor.EvidenceUnavailable) {
				t.Fatalf("wrong internal observation: %+v", observation)
			}
			binary := filepath.Join(t.TempDir(), "fake-pi")
			executortest.WriteFakeEngine(t, binary, "#!/bin/sh\n"+executortest.PiStreamScript(executortest.PiHeader+tc.events)+tc.after)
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
						t.Fatalf("unexpected Complete for %s", tc.wantCode)
					}
					if len(e.Evidence) == 0 || e.Evidence[0].Content != tc.wantText {
						t.Fatalf("canonical text = %#v, want %q", e.Evidence, tc.wantText)
					}
				case executor.FailedEvent:
					terminals++
					var exit *coreexecutor.EngineExitError
					if tc.wantCode == "" || !errors.As(e.Err, &exit) || exit.LegacyRetry ||
						!strings.Contains(e.Reason, tc.wantCode) || (tc.wantReason != "" && exit.Diagnostic.Reason != tc.wantReason) {
						t.Fatalf("failed event = %s, want %s %s", e.Reason, tc.wantCode, tc.wantReason)
					}
					if tc.wantText != "" && !strings.Contains(e.Reason, "stdout (tail): "+tc.wantText) {
						t.Fatalf("missing assistant excerpt: %s", e.Reason)
					}
				}
			}
			if terminals != 1 {
				t.Fatalf("terminal events = %d, want one", terminals)
			}
		})
	}
}

func TestPiJSONRedactsEngineOutput(t *testing.T) {
	// Construct a synthetic credential at runtime and avoid storing it in an event fixture.
	sentinel := fmt.Sprintf("temporary-%s-%s", "fixture", "value")
	t.Setenv("PI_FIXTURE_API_KEY", sentinel)
	var launchLog bytes.Buffer
	oldLog := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&launchLog, nil)))
	defer slog.SetDefault(oldLog)
	logFile, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := logFile.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
			t.Error(err)
		}
	})
	oldStderr := os.Stderr
	os.Stderr = logFile
	defer func() { os.Stderr = oldStderr }()

	binary := filepath.Join(t.TempDir(), "fake-pi")
	script := "#!/bin/sh\n" + executortest.PiStreamScript(executortest.PiHeader) + `
printf '{"type":"message_end","message":{"role":"assistant","stopReason":"error","errorMessage":"401: %s","content":[{"type":"text","text":"safe answer %s"}]}}\n' "$PI_FIXTURE_API_KEY" "$PI_FIXTURE_API_KEY"
prefix=${PI_FIXTURE_API_KEY%-*}
printf 'safe diagnostic %s' "$prefix" >&2
printf '%s\n' "${PI_FIXTURE_API_KEY#"$prefix"}" >&2
` + executortest.PiStreamScript(executortest.PiSettled)
	executortest.WriteFakeEngine(t, binary, script)
	a := NewExecutor(Config{BinaryPath: binary, Timeout: executortest.Timeout(), EnvAllowlist: []string{"PATH", "PI_FIXTURE_API_KEY"}})
	events, err := a.Execute(t.Context(), t.TempDir(), &executor.Quest{Task: executor.TaskIdentity{ID: "item", Description: "prompt"}})
	if err != nil {
		t.Fatal(err)
	}
	failedWithExcerpt := false
	for event := range events {
		if strings.Contains(fmt.Sprintf("%+v", event), sentinel) {
			t.Fatal("synthetic credential reached adapter output")
		}
		if failed, ok := event.(executor.FailedEvent); ok && strings.Contains(failed.Reason, "safe answer") {
			failedWithExcerpt = true
		}
	}
	operatorOutput, err := os.ReadFile(logFile.Name())
	if err != nil {
		t.Fatal(err)
	}
	if !failedWithExcerpt || !bytes.Contains(operatorOutput, []byte("safe answer")) ||
		bytes.Contains(operatorOutput, []byte(sentinel)) || strings.Contains(launchLog.String(), sentinel) {
		t.Fatal("unexpected redaction of evidence or logs")
	}
}
