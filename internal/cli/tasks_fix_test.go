package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/daemon/dispatch"
)

func TestDispatchFixFlags(t *testing.T) {
	base := "weft/lease/" + strings.Repeat("a", 32)
	p := filepath.Join(t.TempDir(), "review")
	for _, s := range []string{"missing", "", "  ", "\xff", "nul\x00", strings.Repeat("a", 65537), "review\n"} {
		if s != "missing" {
			if err := os.WriteFile(p, []byte(s), 0600); err != nil {
				t.Fatal(err)
			}
		}
		cmd := newTasksDispatchCommand()
		if err := cmd.ParseFlags([]string{"--placement", "adhoc", "--fix-base", base, "--fix-feedback-file", p}); err != nil {
			t.Fatal(err)
		}
		params, err := dispatchParamsFromFlags(cmd, []string{"item"})
		if s == "review\n" {
			if err != nil || params.fixFeedback != s || params.fixBase != "refs/heads/"+base {
				t.Fatalf("params=%+v err=%v", params, err)
			}
		} else if err == nil {
			t.Fatalf("accepted invalid input of length %d", len(s))
		}
		for _, flag := range []string{"--fix-base", "--fix-feedback-file"} {
			if !strings.Contains(cmd.UsageString(), flag) {
				t.Fatal(flag)
			}
		}
	}
}

func TestDispatchFixRejectsConflicts(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "feedback")
	if err := os.WriteFile(path, []byte("review"), 0600); err != nil {
		t.Fatal(err)
	}
	base := "refs/heads/weft/lease/" + strings.Repeat("a", 32)
	for _, args := range [][]string{
		{"--fix-base", base},
		{"--fix-feedback-file", path},
		{"--fix-base", base, "--fix-feedback-file", path, "--fix-base", base},
		{"--fix-base", base, "--fix-feedback-file", path, "--fix-feedback-file", path},
		{"--fix-base", base, "--fix-feedback-file", dir},
		{"--fix-base", base, "--fix-feedback-file", "-"},
		{"--fix-base", base + "^", "--fix-feedback-file", path},
		{"--fix-base", base, "--fix-feedback-file", path, "--force"},
		{"--fix-base", base, "--fix-feedback-file", path, "--placement", "pool"},
		{"--fix-base", base, "--fix-feedback-file", path, "--prompt", "wrong"},
		{"--fix-base", base, "--fix-feedback-file", path, "--stage-range", "a..b"},
	} {
		cmd := newTasksDispatchCommand()
		if err := cmd.ParseFlags(append([]string{"--placement", "adhoc"}, args...)); err != nil {
			t.Fatal(err)
		}
		if _, err := dispatchParamsFromFlags(cmd, []string{"item"}); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
}

func TestDispatchFixResumeRefusal(t *testing.T) {
	for _, flag := range []string{"--resume", "--resume-session=old"} {
		cmd := newTasksDispatchCommand()
		if err := cmd.ParseFlags([]string{"--placement", "adhoc", flag, "--fix-base", "weft/lease/" + strings.Repeat("b", 32), "--fix-feedback-file", "unused"}); err != nil {
			t.Fatal(err)
		}
		_, err := dispatchParamsFromFlags(cmd, []string{"item"})
		var typed interface{ ReasonCode() string }
		if !errors.As(err, &typed) || typed.ReasonCode() != "FIX_RESUME_UNSUPPORTED" {
			t.Fatal(err)
		}
	}
}

func TestDispatchFixProviderUnsupportedNextStep(t *testing.T) {
	const wantNext = "The active provider lacks fix-round support. Start a fresh dispatch without fix flags, or apply the reviewer feedback in a manual lane."
	err := dispatch.RefuseInput("FIX_PROVIDER_UNSUPPORTED", errors.New("FIX_PROVIDER_UNSUPPORTED"))
	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			var out bytes.Buffer
			if renderErr := renderDispatchAs(format, &out, dispatch.DispatchOutcome{Placement: "adhoc"}, err); renderErr == nil {
				t.Fatal("expected refusal")
			}
			if !strings.Contains(out.String(), wantNext) {
				t.Fatalf("%s output missing next step: %s", format, out.String())
			}
		})
	}
}

func TestDispatchFixFeedbackFileOverLimitRefusedBeforeDaemon(t *testing.T) {
	path := filepath.Join(t.TempDir(), "feedback")
	if err := os.WriteFile(path, bytes.Repeat([]byte("a"), dispatch.MaxFixFeedback+1), 0600); err != nil {
		t.Fatal(err)
	}
	previous := tasksDispatchInvokerFactory
	calls := 0
	tasksDispatchInvokerFactory = func() (dispatchInvoker, error) {
		calls++
		return nil, errors.New("daemon request must not be made")
	}
	t.Cleanup(func() { tasksDispatchInvokerFactory = previous })
	cmd := newTasksDispatchCommand()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"item", "--placement", "adhoc", "--fix-base", "weft/lease/" + strings.Repeat("a", 32), "--fix-feedback-file", path})
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected refusal")
	}
	var typed interface{ ReasonCode() string }
	if !errors.As(err, &typed) || typed.ReasonCode() != "FIX_FEEDBACK_INVALID" {
		t.Fatalf("refusal = %v, want typed FIX_FEEDBACK_INVALID", err)
	}
	if calls != 0 {
		t.Fatalf("daemon invoker called %d times", calls)
	}
	for _, want := range []string{`error_kind="FIX_FEEDBACK_INVALID"`, "64 KiB"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("refusal output missing %q: %s", want, out.String())
		}
	}
}
