package cliexec

import (
	"io"
	"strings"
	"testing"
	"time"

	coreexec "wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
)

// freezeLimitsClock pins the render-time clock so the two render passes in one
// test produce identical bytes.
func freezeLimitsClock(t *testing.T) time.Time {
	t.Helper()
	previous := limitsNow
	fixed := time.Date(2026, 12, 11, 17, 48, 0, 0, time.UTC)
	limitsNow = func() time.Time { return fixed }
	t.Cleanup(func() { limitsNow = previous })
	return fixed
}

func runnerDataQuest(deadline time.Time, revision *iexecutor.RevisionInfo) *iexecutor.Quest {
	return &iexecutor.Quest{
		Task:     iexecutor.TaskIdentity{ID: "fixture", Title: "Fixture", Description: "do the work", Status: "in_progress", Priority: "high"},
		Revision: revision,
		Limits:   iexecutor.RunLimits{Deadline: deadline, RevisionUsed: 1, RevisionLimit: 3},
	}
}

func assertRunnerTailCounts(t *testing.T, label, prompt string, wantLimits, wantFeedback int) {
	t.Helper()
	if got := strings.Count(prompt, "## Limits"); got != wantLimits {
		t.Errorf("%s: ## Limits count = %d, want %d:\n%s", label, got, wantLimits, prompt)
	}
	if got := strings.Count(prompt, "BEGIN REVIEW DATA"); got != wantFeedback {
		t.Errorf("%s: BEGIN REVIEW DATA count = %d, want %d:\n%s", label, got, wantFeedback, prompt)
	}
}

// TestBuildSpecRendersRunnerTailOnce models the opencode/pi path under the
// structural contract: those adapters pass BuildQuestPromptBody to the CLI
// executor, and buildSpec owns the single tail append. The final prompt must
// carry each block exactly once in both the stdin payload and the trailing-arg
// prompt.
func TestBuildSpecRendersRunnerTailOnce(t *testing.T) {
	deadline := freezeLimitsClock(t).Add(42 * time.Minute)
	revision := &iexecutor.RevisionInfo{Attempt: 1, GateName: "inspect", Findings: []iexecutor.GateFinding{{Severity: "error", Message: "repair"}}}

	for _, tc := range []struct {
		name         string
		quest        *iexecutor.Quest
		wantLimits   int
		wantFeedback int
	}{
		{"limits and feedback", runnerDataQuest(deadline, revision), 1, 1},
		{"limits only", runnerDataQuest(deadline, nil), 1, 0},
		{"feedback only", &iexecutor.Quest{
			Task:     iexecutor.TaskIdentity{ID: "fixture", Title: "Fixture", Description: "do the work"},
			Revision: revision,
		}, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := BuildQuestPromptBody(tc.quest)
			want := BuildQuestPrompt(tc.quest)

			stdinExec := &CLIExecutor{Stdin: true, Prompt: body, Verbosity: coreexec.VerbosityQuiet}
			inv, _, _ := stdinExec.buildSpec(t.TempDir(), tc.quest)
			stdin, err := io.ReadAll(inv.Stdin)
			if err != nil {
				t.Fatal(err)
			}
			assertRunnerTailCounts(t, "stdin", string(stdin), tc.wantLimits, tc.wantFeedback)
			if string(stdin) != want {
				t.Errorf("stdin payload is not the body plus one tail:\nwant:\n%q\ngot:\n%q", want, stdin)
			}

			argExec := &CLIExecutor{Prompt: body, Args: []string{"prefix"}, Verbosity: coreexec.VerbosityQuiet}
			inv, _, _ = argExec.buildSpec(t.TempDir(), tc.quest)
			argPrompt := inv.Args[len(inv.Args)-1]
			assertRunnerTailCounts(t, "arg", argPrompt, tc.wantLimits, tc.wantFeedback)
			if argPrompt != want {
				t.Errorf("trailing-arg prompt is not the body plus one tail:\nwant:\n%q\ngot:\n%q", want, argPrompt)
			}
		})
	}
}

// TestAppendRunnerDataMatchesLegacyPairForCleanPrompts keeps the existing byte
// output: for a prompt that carries no runner tail, the unified helper is
// exactly the two appenders it replaces.
func TestAppendRunnerDataMatchesLegacyPairForCleanPrompts(t *testing.T) {
	deadline := freezeLimitsClock(t).Add(42 * time.Minute)
	revision := &iexecutor.RevisionInfo{Attempt: 1, GateName: "inspect", Findings: []iexecutor.GateFinding{{Severity: "error", Message: "repair"}}}
	for _, tc := range []struct {
		name  string
		quest *iexecutor.Quest
	}{
		{"limits and feedback", runnerDataQuest(deadline, revision)},
		{"limits only", runnerDataQuest(deadline, nil)},
		{"feedback only", &iexecutor.Quest{Task: iexecutor.TaskIdentity{ID: "fixture", Description: "do the work"}, Revision: revision}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := "# Task: Fixture\n\n## Description\ndo the work\n\n"
			want := AppendFeedbackData(AppendLimitsData(base, tc.quest), tc.quest)
			if got := AppendRunnerData(base, tc.quest); got != want {
				t.Fatalf("clean-prompt bytes changed\nwant:\n%q\ngot:\n%q", want, got)
			}
		})
	}
}

// TestBuildSpecRendersRunnerTailAcrossMinuteBoundary is the injected-clock
// opencode/pi case: the adapter body is rendered at first, then buildSpec
// appends the tail at second, a minute later, so the minutes-remaining field
// differs between the two renders. Structure, not matching, must keep the tail
// single.
func TestBuildSpecRendersRunnerTailAcrossMinuteBoundary(t *testing.T) {
	first := time.Date(2026, 12, 11, 17, 48, 59, 0, time.UTC)
	second := time.Date(2026, 12, 11, 17, 49, 0, 0, time.UTC)
	deadline := first.Add(42 * time.Minute) // 18:30:59: 42 min at first, 41 min at second.
	revision := &iexecutor.RevisionInfo{Attempt: 1, GateName: "inspect", Findings: []iexecutor.GateFinding{{Severity: "error", Message: "repair"}}}
	previous := limitsNow
	defer func() { limitsNow = previous }()

	for _, tc := range []struct {
		name                     string
		quest                    *iexecutor.Quest
		wantLimits, wantFeedback int
	}{
		{"limits and feedback", runnerDataQuest(deadline, revision), 1, 1},
		{"limits only", runnerDataQuest(deadline, nil), 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			limitsNow = func() time.Time { return first }
			body := BuildQuestPromptBody(tc.quest)
			limitsNow = func() time.Time { return second }
			want := BuildQuestPrompt(tc.quest)
			if renderLimitsData(tc.quest, first) == renderLimitsData(tc.quest, second) {
				t.Fatal("fixture does not cross a minute boundary")
			}

			stdinExec := &CLIExecutor{Stdin: true, Prompt: body, Verbosity: coreexec.VerbosityQuiet}
			inv, _, _ := stdinExec.buildSpec(t.TempDir(), tc.quest)
			stdin, err := io.ReadAll(inv.Stdin)
			if err != nil {
				t.Fatal(err)
			}
			assertRunnerTailCounts(t, "stdin", string(stdin), tc.wantLimits, tc.wantFeedback)
			if string(stdin) != want {
				t.Errorf("minute boundary changed the tail:\nwant:\n%q\ngot:\n%q", want, stdin)
			}

			argExec := &CLIExecutor{Prompt: body, Args: []string{"prefix"}, Verbosity: coreexec.VerbosityQuiet}
			inv, _, _ = argExec.buildSpec(t.TempDir(), tc.quest)
			argPrompt := inv.Args[len(inv.Args)-1]
			assertRunnerTailCounts(t, "arg", argPrompt, tc.wantLimits, tc.wantFeedback)
			if argPrompt != want {
				t.Errorf("minute boundary changed the trailing-arg tail:\nwant:\n%q\ngot:\n%q", want, argPrompt)
			}
		})
	}
}
