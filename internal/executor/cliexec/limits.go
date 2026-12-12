package cliexec

import (
	"fmt"
	"strings"
	"time"

	iexecutor "wefthq.dev/weft/internal/executor"
)

// limitsNow is the render-time clock for the time-remaining line. Tests replace
// it with a fixed instant; production reads the wall clock.
var limitsNow = time.Now

// RenderLimitsData renders the runner's own execution limits — this attempt's
// deadline and, on a revision round, the rounds used and remaining — as one
// short prompt section. It returns "" when the quest carries no limit, so a
// prompt with no limits is byte-identical to one rendered before this section
// existed. Remaining time is computed at render time and shown in whole
// minutes, so the output stays stable.
//
// The deadline is the per-attempt cap the runner armed on this attempt, not the
// stage's total budget: the runner arms a fresh cap for every attempt, including
// after a resume. This is runner data, not an instruction that changes scope.
func RenderLimitsData(quest *iexecutor.Quest) string {
	return renderLimitsData(quest, limitsNow())
}

func renderLimitsData(quest *iexecutor.Quest, now time.Time) string {
	if quest == nil {
		return ""
	}
	var lines []string
	if !quest.Limits.Deadline.IsZero() {
		remaining := quest.Limits.Deadline.Sub(now)
		if remaining < 0 {
			remaining = 0
		}
		lines = append(lines, fmt.Sprintf("- This attempt's deadline: %s (about %d min remaining at prompt time; the runner stops this attempt then)", quest.Limits.Deadline.UTC().Format(time.RFC3339), int(remaining/time.Minute)))
	}
	if quest.Revision != nil && (quest.Limits.RevisionUsed > 0 || quest.Limits.RevisionLimit > 0) {
		remaining := quest.Limits.RevisionLimit - quest.Limits.RevisionUsed
		if remaining < 0 {
			remaining = 0
		}
		if quest.Limits.StageMayCapRevisions {
			// A workflow stage can set max_revision_rounds below the lease-wide
			// budget. The executing stage is not visible here, so qualify the
			// lease-wide count instead of recounting it.
			lines = append(lines, fmt.Sprintf("- Revisions: %d used, %d remaining across this lease; this stage may set a lower limit", quest.Limits.RevisionUsed, remaining))
		} else {
			lines = append(lines, fmt.Sprintf("- Revision rounds: %d used, %d remaining", quest.Limits.RevisionUsed, remaining))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "## Limits\n" + strings.Join(lines, "\n")
}

// limitsDeadlinePrefix, limitsDeadlineMid and limitsDeadlineSuffix bracket the
// one time-varying field in a rendered limits block: the whole minutes
// remaining. The deadline's RFC3339 value sits between the prefix and the mid
// token, so a block rendered for another deadline cannot match.
const (
	limitsDeadlinePrefix = "- This attempt's deadline: "
	limitsDeadlineMid    = " (about "
	limitsDeadlineSuffix = " min remaining at prompt time; the runner stops this attempt then)"
)

// limitsBlockMatches reports whether candidate is the limits block rendered for
// quest, allowing the minutes-remaining integer to differ between renders. The
// exact RFC3339 deadline and the fully time-invariant revision line are
// compared byte for byte, so a block rendered for another lease or deadline does
// not match.
func limitsBlockMatches(candidate string, quest *iexecutor.Quest) bool {
	canonical := RenderLimitsData(quest)
	if canonical == "" {
		return false
	}
	want := strings.Split(canonical, "\n")
	got := strings.Split(candidate, "\n")
	if len(got) != len(want) {
		return false
	}
	deadlineLine := -1
	for i, line := range want {
		if strings.HasPrefix(line, limitsDeadlinePrefix) {
			deadlineLine = i
			break
		}
	}
	for i := range want {
		if i == deadlineLine {
			if !deadlineLineMatches(got[i], quest) {
				return false
			}
			continue
		}
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// deadlineLineMatches reports whether line is a rendered deadline line for
// quest. It pins the fixed prefix and suffix and the exact RFC3339 deadline, and
// accepts any non-negative integer for the minutes remaining.
func deadlineLineMatches(line string, quest *iexecutor.Quest) bool {
	want := limitsDeadlinePrefix + quest.Limits.Deadline.UTC().Format(time.RFC3339) + limitsDeadlineMid
	if !strings.HasPrefix(line, want) {
		return false
	}
	rest := line[len(want):]
	if !strings.HasSuffix(rest, limitsDeadlineSuffix) {
		return false
	}
	minutes := rest[:len(rest)-len(limitsDeadlineSuffix)]
	if minutes == "" {
		return false
	}
	for i := 0; i < len(minutes); i++ {
		if minutes[i] < '0' || minutes[i] > '9' {
			return false
		}
	}
	return true
}

// limitsBlockAtTail reports whether s ends with the limits block rendered for
// quest, with its minutes field allowed to vary, separated from the preceding
// body by a blank line.
func limitsBlockAtTail(s string, quest *iexecutor.Quest) bool {
	canonical := RenderLimitsData(quest)
	if canonical == "" {
		return false
	}
	want := strings.Split(canonical, "\n")
	lines := strings.Split(s, "\n")
	if len(lines) < len(want) {
		return false
	}
	if len(lines) > len(want) && lines[len(lines)-len(want)-1] != "" {
		return false
	}
	return limitsBlockMatches(strings.Join(lines[len(lines)-len(want):], "\n"), quest)
}

// AppendLimitsData appends the runner-limits section to a text prompt. It
// returns the prompt unchanged when there is nothing to show or when the exact
// section is already the prompt's tail, so repeated rendering stays stable.
func AppendLimitsData(prompt string, quest *iexecutor.Quest) string {
	block := RenderLimitsData(quest)
	if block == "" || strings.HasSuffix(strings.TrimRight(prompt, "\n"), block) {
		return prompt
	}
	body := strings.TrimRight(prompt, "\n")
	if body == "" {
		return block + "\n"
	}
	return body + "\n\n" + block + "\n"
}
