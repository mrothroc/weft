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

// TestBuildSpecRendersRunnerTailOnce reproduces the opencode/pi path: those
// adapters set CLIExecutor.Prompt to BuildQuestPrompt's output, which already
// ends with the limits and feedback blocks, and buildSpec applies the pair
// again. Each block must appear exactly once in both the stdin payload and the
// trailing-arg prompt.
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
			built := BuildQuestPrompt(tc.quest)

			stdinExec := &CLIExecutor{Stdin: true, Prompt: built, Verbosity: coreexec.VerbosityQuiet}
			inv, _, _ := stdinExec.buildSpec(t.TempDir(), tc.quest)
			stdin, err := io.ReadAll(inv.Stdin)
			if err != nil {
				t.Fatal(err)
			}
			assertRunnerTailCounts(t, "stdin", string(stdin), tc.wantLimits, tc.wantFeedback)
			if string(stdin) != built {
				t.Errorf("stdin payload is not the already-rendered prompt:\nwant:\n%q\ngot:\n%q", built, stdin)
			}

			argExec := &CLIExecutor{Prompt: built, Args: []string{"prefix"}, Verbosity: coreexec.VerbosityQuiet}
			inv, _, _ = argExec.buildSpec(t.TempDir(), tc.quest)
			argPrompt := inv.Args[len(inv.Args)-1]
			assertRunnerTailCounts(t, "arg", argPrompt, tc.wantLimits, tc.wantFeedback)
			if argPrompt != built {
				t.Errorf("trailing-arg prompt is not the already-rendered prompt:\nwant:\n%q\ngot:\n%q", built, argPrompt)
			}
		})
	}
}

// TestAppendRunnerDataIdempotent pins that applying the helper twice equals
// applying it once, for each block combination.
func TestAppendRunnerDataIdempotent(t *testing.T) {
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
		{"feedback only", &iexecutor.Quest{Task: iexecutor.TaskIdentity{ID: "fixture", Description: "do the work"}, Revision: revision}, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			once := AppendRunnerData("body text", tc.quest)
			twice := AppendRunnerData(once, tc.quest)
			if twice != once {
				t.Fatalf("not idempotent:\nonce:\n%q\ntwice:\n%q", once, twice)
			}
			assertRunnerTailCounts(t, "once", once, tc.wantLimits, tc.wantFeedback)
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

// TestAppendRunnerDataInsertsLimitsAheadOfFeedbackTail covers a partial tail:
// the feedback block is already the prompt's tail but limits is missing. Limits
// must land before feedback and feedback must stay once.
func TestAppendRunnerDataInsertsLimitsAheadOfFeedbackTail(t *testing.T) {
	deadline := freezeLimitsClock(t).Add(42 * time.Minute)
	revision := &iexecutor.RevisionInfo{Attempt: 1, GateName: "inspect", Findings: []iexecutor.GateFinding{{Severity: "error", Message: "repair"}}}
	quest := runnerDataQuest(deadline, revision)
	feedback := RenderFeedbackData(quest)
	base := "# Task: Fixture\n\nbody\n\n" + feedback + "\n"
	got := AppendRunnerData(base, quest)
	assertRunnerTailCounts(t, "insert", got, 1, 1)
	limitsAt := strings.Index(got, "## Limits")
	feedbackAt := strings.Index(got, "BEGIN REVIEW DATA")
	if limitsAt < 0 || feedbackAt < 0 || limitsAt > feedbackAt {
		t.Fatalf("limits did not land before feedback:\n%s", got)
	}
}

// TestAppendRunnerDataAnchorsMatchingAtTail proves a limits block that appears
// in the prompt body is not mistaken for an already-rendered tail.
func TestAppendRunnerDataAnchorsMatchingAtTail(t *testing.T) {
	deadline := freezeLimitsClock(t).Add(42 * time.Minute)
	quest := runnerDataQuest(deadline, nil)
	limits := RenderLimitsData(quest)
	body := "intro " + limits + " trailing body text"
	got := AppendRunnerData(body, quest)
	if want := AppendFeedbackData(AppendLimitsData(body, quest), quest); got != want {
		t.Fatalf("mid-prompt limits copy changed the append path:\nwant:\n%q\ngot:\n%q", want, got)
	}
	if n := strings.Count(got, "## Limits"); n != 2 {
		t.Fatalf("tail anchoring did not append the real block: count=%d\n%s", n, got)
	}
}
