package cliexec

import (
	"strings"
	"testing"
	"time"

	iexecutor "wefthq.dev/weft/internal/executor"
)

func TestRenderLimitsData(t *testing.T) {
	now := time.Date(2026, 12, 11, 17, 48, 0, 0, time.UTC)
	deadline := time.Date(2026, 12, 11, 18, 30, 0, 0, time.UTC)
	revision := &iexecutor.RevisionInfo{Attempt: 1, GateName: "inspect"}

	for _, tc := range []struct {
		name  string
		quest *iexecutor.Quest
		want  string
	}{
		{
			name:  "no limits",
			quest: &iexecutor.Quest{},
			want:  "",
		},
		{
			name:  "deadline only",
			quest: &iexecutor.Quest{Limits: iexecutor.RunLimits{Deadline: deadline}},
			want:  "## Limits\n- This attempt's deadline: 2026-12-11T18:30:00Z (about 42 min remaining at prompt time; the runner stops this attempt then)",
		},
		{
			name: "deadline and revision",
			quest: &iexecutor.Quest{
				Revision: revision,
				Limits:   iexecutor.RunLimits{Deadline: deadline, RevisionUsed: 1, RevisionLimit: 3},
			},
			want: "## Limits\n" +
				"- This attempt's deadline: 2026-12-11T18:30:00Z (about 42 min remaining at prompt time; the runner stops this attempt then)\n" +
				"- Revision rounds: 1 used, 2 remaining",
		},
		{
			name: "revision with zero remaining",
			quest: &iexecutor.Quest{
				Revision: revision,
				Limits:   iexecutor.RunLimits{RevisionUsed: 3, RevisionLimit: 3},
			},
			want: "## Limits\n- Revision rounds: 3 used, 0 remaining",
		},
		{
			name: "workflow lease revision wording",
			quest: &iexecutor.Quest{
				Revision: revision,
				Limits:   iexecutor.RunLimits{RevisionUsed: 1, RevisionLimit: 3, StageMayCapRevisions: true},
			},
			want: "## Limits\n- Revisions: 1 used, 2 remaining across this lease; this stage may set a lower limit",
		},
		{
			name: "revision without runner values renders nothing",
			quest: &iexecutor.Quest{
				Revision: &iexecutor.RevisionInfo{Attempt: 1, GateName: "inspect"},
			},
			want: "",
		},
		{
			name: "deadline already passed floors at zero",
			quest: &iexecutor.Quest{
				Limits: iexecutor.RunLimits{Deadline: now.Add(-time.Hour)},
			},
			want: "## Limits\n- This attempt's deadline: 2026-12-11T16:48:00Z (about 0 min remaining at prompt time; the runner stops this attempt then)",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderLimitsData(tc.quest, now); got != tc.want {
				t.Fatalf("renderLimitsData mismatch\nwant:\n%q\ngot:\n%q", tc.want, got)
			}
		})
	}
}

func TestRenderLimitsDataCallsDeadlineAttemptNotStage(t *testing.T) {
	now := time.Date(2026, 12, 11, 17, 48, 0, 0, time.UTC)
	quest := &iexecutor.Quest{Limits: iexecutor.RunLimits{Deadline: now.Add(42 * time.Minute)}}
	got := renderLimitsData(quest, now)
	if !strings.Contains(got, "This attempt's deadline:") {
		t.Fatalf("limits line does not name the attempt: %q", got)
	}
	if strings.Contains(strings.ToLower(got), "stage") {
		t.Fatalf("limits line calls the per-attempt deadline the stage's total time: %q", got)
	}
	if !strings.Contains(got, "the runner stops this attempt then") {
		t.Fatalf("limits line does not say the runner stops this attempt: %q", got)
	}
}

func TestRenderLimitsDataUsesInjectedClock(t *testing.T) {
	restore := limitsNow
	t.Cleanup(func() { limitsNow = restore })
	fixed := time.Date(2026, 12, 11, 17, 48, 0, 0, time.UTC)
	limitsNow = func() time.Time { return fixed }

	quest := &iexecutor.Quest{Limits: iexecutor.RunLimits{Deadline: fixed.Add(42 * time.Minute)}}
	got := RenderLimitsData(quest)
	if !strings.Contains(got, "about 42 min remaining at prompt time") {
		t.Fatalf("injected clock not used: %q", got)
	}
}

func TestAppendLimitsDataPreservesEmptyAndIdempotent(t *testing.T) {
	quest := &iexecutor.Quest{}
	if got := AppendLimitsData("body", quest); got != "body" {
		t.Fatalf("no limits changed the prompt: %q", got)
	}
	deadline := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	quest = &iexecutor.Quest{Limits: iexecutor.RunLimits{Deadline: deadline}}
	once := AppendLimitsData("body", quest)
	if !strings.Contains(once, "This attempt's deadline: 2000-01-01T00:00:00Z") {
		t.Fatalf("limits block missing: %q", once)
	}
	if twice := AppendLimitsData(once, quest); twice != once {
		t.Fatalf("append is not idempotent:\n%q\n%q", once, twice)
	}
}
