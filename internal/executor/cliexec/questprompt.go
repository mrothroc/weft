package cliexec

import (
	"fmt"
	"strings"

	iexecutor "wefthq.dev/weft/internal/executor"
)

const namedResultInstruction = "Commit your changes locally on the current branch; do not push."

// EngineProcessRule is the shared process-hygiene instruction for every managed
// engine invocation. An engine that generated synthetic load once left
// double-forked loops running for hours, and a shared-host pkill can kill other
// sessions' processes, so the rule is prepended for every managed run.
const EngineProcessRule = "Process hygiene: do not start background load generators or detached processes (no nohup, setsid, disown or trailing &). Never use pkill or killall. Before you finish, stop and reap every process you started, by its PID or process group. Keep scratch files inside the workspace, never under /tmp or another shared directory."

// PrependEngineProcessRule adds the process-hygiene rule ahead of the
// description. It is idempotent: a description that already carries the rule is
// returned unchanged.
func PrependEngineProcessRule(description string) string {
	for line := range strings.SplitSeq(description, "\n") {
		if strings.TrimSpace(line) == EngineProcessRule {
			return description
		}
	}
	if description == "" {
		return EngineProcessRule
	}
	return EngineProcessRule + "\n" + description
}

// PrependNamedResultInstruction adds retained-branch guidance after the caller
// verifies the managed acquisition. Older workflows may already carry this line.
func PrependNamedResultInstruction(description string) string {
	for line := range strings.SplitSeq(description, "\n") {
		if strings.TrimSpace(line) == namedResultInstruction {
			return description
		}
	}
	if description == "" {
		return namedResultInstruction
	}
	return namedResultInstruction + "\n" + description
}

// BuildQuestPromptBody renders the task/context body of a plain-text markdown
// prompt for CLI engines that do not use MCP tools (codex, opencode). Domain
// sections arrive pre-rendered via quest.RenderedSections and are spliced
// immediately after the description section. It is the single shared body
// builder for those adapters.
//
// The runner limits and feedback tail is deliberately NOT part of the body.
// Adapters that hand their text to the CLI executor (opencode, pi) pass this
// body: buildSpec owns the single tail append on that path. Callers that send
// the prompt straight to cliexec.Run (codex) or to a CLI engine that does not
// use buildSpec use BuildQuestPrompt, which appends the tail once.
//
// Claude deliberately does NOT use this: its richer template-based prompt
// lives in internal/executor/claude (GeneratePrompt), kept adapter-local by
// design (A4) because Claude's MCP-aware prompt and output parsing are
// engine-specific.
func BuildQuestPromptBody(quest *iexecutor.Quest) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# Task: %s\n\n", quest.Task.Title)

	if quest.Task.Description != "" {
		fmt.Fprintf(&b, "## Description\n%s\n\n", quest.Task.Description)
	}

	for _, s := range quest.RenderedSections {
		if s != "" {
			fmt.Fprintf(&b, "%s\n\n", s)
		}
	}

	fmt.Fprintf(&b, "## Status\n- **Current**: %s\n- **Priority**: %s\n\n", quest.Task.Status, quest.Task.Priority)

	for _, s := range iexecutor.RenderableExtra(quest.Context.Extra) {
		if s != "" {
			fmt.Fprintf(&b, "%s\n\n", s)
		}
	}

	if len(quest.Context.Knowledge) > 0 {
		b.WriteString("## Relevant Decisions\n")
		for _, k := range quest.Context.Knowledge {
			summary := strings.TrimSpace(k.Summary)
			if summary == "" {
				summary = strings.TrimSpace(k.Path)
			}
			if k.Kind != "" {
				fmt.Fprintf(&b, "- **%s** [%s]: %s\n", k.Title, k.Kind, summary)
			} else {
				fmt.Fprintf(&b, "- **%s**: %s\n", k.Title, summary)
			}
		}
		b.WriteString("\n")
	}

	if len(quest.Verification) > 0 {
		b.WriteString("## Verification Commands\nRun these commands to verify your work:\n")
		for _, v := range quest.Verification {
			if v.Command != "" {
				fmt.Fprintf(&b, "- `%s`", v.Command)
				if v.Description != "" {
					fmt.Fprintf(&b, " -- %s", v.Description)
				}
				b.WriteString("\n")
			} else if v.Description != "" {
				fmt.Fprintf(&b, "- %s\n", v.Description)
			}
		}
		b.WriteString("\n")
	}

	if quest.AgentGuide != "" {
		fmt.Fprintf(&b, "%s\n", quest.AgentGuide)
	}

	return b.String()
}

// BuildQuestPrompt renders a complete CLI engine prompt: BuildQuestPromptBody
// plus the runner limits and feedback tail, appended exactly once.
func BuildQuestPrompt(quest *iexecutor.Quest) string {
	return AppendRunnerData(BuildQuestPromptBody(quest), quest)
}
