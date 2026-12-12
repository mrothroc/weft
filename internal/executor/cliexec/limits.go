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
		// timefmt-format-allow: human-readable deadline in the engine prompt text; never stored, compared or parsed back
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

// AppendLimitsData appends the runner-limits section to a text prompt. It is a
// plain append: the single structural appender (AppendRunnerData) is applied
// exactly once per prompt, so no suffix or content inspection is needed here.
func AppendLimitsData(prompt string, quest *iexecutor.Quest) string {
	block := RenderLimitsData(quest)
	if block == "" {
		return prompt
	}
	body := strings.TrimRight(prompt, "\n")
	if body == "" {
		return block + "\n"
	}
	return body + "\n\n" + block + "\n"
}
