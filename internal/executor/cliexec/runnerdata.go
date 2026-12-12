package cliexec

import (
	iexecutor "wefthq.dev/weft/internal/executor"
)

// AppendRunnerData appends the runner-readable tail — the limits section and
// then the feedback section, in that order — to a prompt. It is the single
// structural owner of that tail: every prompt path applies it exactly once, so
// it does no suffix or content matching. The earlier heuristics could not
// survive the limits block's render-time minutes field, and treating untrusted
// rendered text as structure was the wrong owner.
//
// Text paths apply it once: claude's GeneratePrompt after its template,
// BuildQuestPrompt after its body, and buildSpec when it builds the invocation.
// Adapters that hand their text to buildSpec (opencode, pi) pass
// BuildQuestPromptBody, so buildSpec is the only appender on that path. The
// JSON wire is the separate structural copy in QuestWithFeedbackData.
func AppendRunnerData(prompt string, quest *iexecutor.Quest) string {
	return AppendFeedbackData(AppendLimitsData(prompt, quest), quest)
}
