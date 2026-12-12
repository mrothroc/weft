package cliexec

import (
	"strings"

	iexecutor "wefthq.dev/weft/internal/executor"
)

// AppendRunnerData applies the runner-readable tail — the limits section and
// then the feedback section, in that order — to a prompt as one unit. It
// returns the prompt unchanged when it already ends with that tail, and
// otherwise appends only the parts that are missing. An adapter that hands
// buildSpec an already-rendered prompt (opencode and pi pass BuildQuestPrompt's
// output as CLIExecutor.Prompt) therefore does not accumulate a second tail.
//
// The limits block is recognised by its time-invariant content (the exact
// deadline and revision line) with the minutes-remaining integer allowed to
// differ, so a minute boundary between two renders does not defeat the match.
// Matching is anchored at the tail, never strings.Contains: feedback text is
// untrusted data and could contain a copy of either block.
func AppendRunnerData(prompt string, quest *iexecutor.Quest) string {
	limits := RenderLimitsData(quest)
	feedback := RenderFeedbackData(quest)
	if limits == "" && feedback == "" {
		return prompt
	}
	if runnerTailRendered(prompt, quest) {
		return prompt
	}
	trimmed := strings.TrimRight(prompt, "\n")
	// A feedback block already at the tail with the limits block missing: place
	// limits ahead of it so the canonical order holds and feedback stays once.
	if limits != "" && feedback != "" && strings.HasSuffix(trimmed, feedback) {
		prefix := strings.TrimRight(trimmed[:len(trimmed)-len(feedback)], "\n")
		return prefix + runnerDataTail(limits, feedback)
	}
	// Neither tail is present (or only limits is): the two appenders produce
	// exactly the bytes this helper must add.
	return AppendFeedbackData(AppendLimitsData(prompt, quest), quest)
}

// runnerTailRendered reports whether prompt already ends with the runner tail:
// the limits block (its minutes-remaining field allowed to vary with the render
// clock) and then the feedback block when one is present. It is anchored at the
// tail, never strings.Contains.
func runnerTailRendered(prompt string, quest *iexecutor.Quest) bool {
	limits := RenderLimitsData(quest)
	feedback := RenderFeedbackData(quest)
	trimmed := strings.TrimRight(prompt, "\n")
	switch {
	case limits == "" && feedback == "":
		return true
	case limits != "" && feedback == "":
		return limitsBlockAtTail(trimmed, quest)
	case limits == "" && feedback != "":
		return strings.HasSuffix(trimmed, "\n\n"+feedback)
	default:
		if !strings.HasSuffix(trimmed, feedback) {
			return false
		}
		before := strings.TrimRight(trimmed[:len(trimmed)-len(feedback)], "\n")
		return limitsBlockAtTail(before, quest)
	}
}

// runnerDataTail renders the exact bytes the limits and feedback appenders add,
// limits first, each as a "\n\n"-separated section ending in one newline. An
// empty section contributes nothing.
func runnerDataTail(limits, feedback string) string {
	var b strings.Builder
	if limits != "" {
		b.WriteString("\n\n")
		b.WriteString(limits)
		b.WriteString("\n")
	}
	if feedback != "" {
		b.WriteString("\n\n")
		b.WriteString(feedback)
		b.WriteString("\n")
	}
	return b.String()
}
