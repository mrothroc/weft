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

// BuildQuestPrompt renders a Quest as a plain-text markdown prompt
// for CLI engines that do not use MCP tools (codex, opencode). Domain
// sections arrive pre-rendered via quest.RenderedSections and are spliced
// immediately after the description section. It is the single shared prompt
// builder for those adapters — it used to exist as near-identical private
// copies in internal/executor/codex and internal/executor/opencode
// (deduplicated as part of the A5 registry unification).
//
// Claude deliberately does NOT use this: its richer template-based prompt
// lives in internal/executor/claude (GeneratePrompt), kept adapter-local by
// design (A4) because Claude's MCP-aware prompt and output parsing are
// engine-specific.
func BuildQuestPrompt(quest *iexecutor.Quest) string {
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

	// The limits and feedback blocks are one tail, rendered once even when the
	// caller already supplied it.
	return AppendRunnerData(b.String(), quest)
}
