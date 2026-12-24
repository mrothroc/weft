package cliexec

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

func TestEnvironmentProblemDetailRedactedAtBoundaries(t *testing.T) {
	const secret = "sk-1234567890abcdefghijkl"
	attempts := []struct {
		name string
		line string
	}{
		{"plain", "ENVIRONMENT_PROBLEM/v1 credential token " + secret},
		{"leading-spaces-tab", "  \tENVIRONMENT_PROBLEM/v1 credential token " + secret},
		{"leading-unicode-space", "\u00a0ENVIRONMENT_PROBLEM/v1 credential token " + secret},
	}
	t.Run("ordinary-output-streamed", func(t *testing.T) {
		var capture, tee bytes.Buffer
		writer := wrapStdoutTransform(nil)(&capture, &tee)
		if _, err := writer.Write([]byte("ordinary line")); err != nil {
			t.Fatal(err)
		}
		if tee.String() != "ordinary line" {
			t.Fatalf("ordinary output was delayed: %q", tee.String())
		}
		if err := writer.(*reportStdoutCloser).Close(); err != nil {
			t.Fatal(err)
		}
		if capture.String() != "ordinary line" {
			t.Fatalf("capture = %q", capture.String())
		}
	})
	t.Run("live-output", func(t *testing.T) {
		for _, attempt := range attempts {
			t.Run(attempt.name, func(t *testing.T) {
				var capture, tee bytes.Buffer
				writer := wrapStdoutTransform(nil)(&capture, &tee)
				input := "ordinary line\n" + attempt.line + "\n"
				// Split byte-by-byte so prefix and leading-whitespace buffering
				// crosses write boundaries the way a chunked stream can.
				for i := 0; i < len(input); i++ {
					if _, err := writer.Write([]byte{input[i]}); err != nil {
						t.Fatal(err)
					}
				}
				if err := writer.(*reportStdoutCloser).Close(); err != nil {
					t.Fatal(err)
				}
				for name, got := range map[string]string{"capture": capture.String(), "live": tee.String()} {
					if strings.Contains(got, secret) {
						t.Fatalf("%s leaked secret: %q", name, got)
					}
					if !strings.Contains(got, "[REDACTED]") {
						t.Fatalf("%s lost the redacted report: %q", name, got)
					}
				}
				if !strings.Contains(tee.String(), "ordinary line\nENVIRONMENT_PROBLEM/v1 credential") &&
					!strings.Contains(tee.String(), "ordinary line\n  \tENVIRONMENT_PROBLEM/v1 credential") &&
					!strings.Contains(tee.String(), "ordinary line\n\u00a0ENVIRONMENT_PROBLEM/v1 credential") {
					t.Fatalf("live output did not preserve the report line shape: %q", tee.String())
				}
			})
		}
	})
	t.Run("retained-evidence", func(t *testing.T) {
		for _, attempt := range attempts {
			t.Run(attempt.name, func(t *testing.T) {
				result := execproc.Result{
					Stdout: attempt.line + "\n",
					Stderr: "diagnostic\n" + attempt.line + "\n",
				}
				evidence := BuildEvidence(result, "fixture")
				if len(evidence) != 2 {
					t.Fatalf("evidence length = %d", len(evidence))
				}
				for _, item := range evidence {
					if strings.Contains(item.Content, secret) {
						t.Fatalf("evidence leaked secret: %q", item.Content)
					}
					if !strings.Contains(item.Content, "[REDACTED]") {
						t.Fatalf("evidence lost redacted detail: %q", item.Content)
					}
				}
			})
		}
	})
	t.Run("cli-evidence-and-detail", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("uses sh")
		}
		sh, err := exec.LookPath("sh")
		if err != nil {
			t.Skip("sh unavailable")
		}
		script := "printf '%s\\n' '  ENVIRONMENT_PROBLEM/v1 credential token " + secret + "'; exit 5"
		e := &CLIExecutor{AdapterKind: "fixture", Binary: sh, Args: []string{"-c", script}, Stdin: true, Verbosity: coreexecutor.VerbosityQuiet}
		ch, err := e.Execute(context.Background(), t.TempDir(), newQuest("t1", "fixture"))
		if err != nil {
			t.Fatal(err)
		}
		var terminal iexecutor.Event
		for ev := range ch {
			terminal = ev
		}
		failed, ok := terminal.(iexecutor.FailedEvent)
		if !ok {
			t.Fatalf("terminal = %#v", terminal)
		}
		var problem *coreexecutor.EnvironmentProblemError
		if !errors.As(failed.Err, &problem) || problem.Problem.Kind != "credential" {
			t.Fatalf("err = %v", failed.Err)
		}
		if strings.Contains(problem.Problem.Detail, secret) || !strings.Contains(problem.Problem.Detail, "[REDACTED]") {
			t.Fatalf("detail = %q", problem.Problem.Detail)
		}
		if strings.Contains(failed.Reason, secret) || !strings.Contains(failed.Reason, "[REDACTED]") {
			t.Fatalf("reason = %q", failed.Reason)
		}
		for _, ev := range failed.Evidence {
			if strings.Contains(ev.Content, secret) {
				t.Fatalf("secret leaked in evidence: %q", ev.Content)
			}
			if !strings.Contains(ev.Content, "[REDACTED]") {
				t.Fatalf("evidence lost redacted detail: %q", ev.Content)
			}
		}
	})
}
