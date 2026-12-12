package cliexec

import (
	"strings"

	iexecutor "wefthq.dev/weft/internal/executor"
)

// AppendRunnerData applies the runner-readable tail — the limits section and
// then the feedback section, in that order — to a prompt as one unit. It
// returns the prompt unchanged when it already ends with exactly that tail, and
// otherwise appends only the parts that are missing. An adapter that hands
// buildSpec an already-rendered prompt (opencode and pi pass BuildQuestPrompt's
// output as CLIExecutor.Prompt) therefore does not accumulate a second tail.
//
// Matching is anchored at the tail, never strings.Contains: feedback text is
// untrusted data and could contain a copy of either block.
func AppendRunnerData(prompt string, quest *iexecutor.Quest) string {
	limits := RenderLimitsData(quest)
	feedback := RenderFeedbackData(quest)
	if limits == "" && feedback == "" {
		return prompt
	}
	tail := runnerDataTail(limits, feedback)
	trimmed := strings.TrimRight(prompt, "\n")
	if strings.HasSuffix(trimmed, strings.TrimRight(tail, "\n")) {
		return prompt
	}
	// A feedback block already at the tail with the limits block missing: place
	// limits ahead of it so the canonical order holds and feedback stays once.
	if limits != "" && feedback != "" && strings.HasSuffix(trimmed, feedback) {
		prefix := strings.TrimRight(trimmed[:len(trimmed)-len(feedback)], "\n")
		return prefix + tail
	}
	// Neither tail is present (or only limits is): the two appenders produce
	// exactly the bytes this helper must add.
	return AppendFeedbackData(AppendLimitsData(prompt, quest), quest)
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
