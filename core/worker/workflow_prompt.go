package worker

import (
	"fmt"
	"regexp"
	"slices"
	"strings"

	"wefthq.dev/weft/core/executor"
)

const workflowScopeFence = "SCOPE: You are assigned to ONE task only. Complete ONLY this task. Do NOT work on other tasks in this release or related tasks you discover. If you identify adjacent work that should be done, note it in your output but do NOT implement it."

var scopePathPattern = regexp.MustCompile(`\b(?:core|internal|pkg|cmd|plugins|docs|test)(?:/[A-Za-z0-9._-]+)+\b`)

// augmentLeaseForWorkflowPrompt folds the scope fence + per-state prompt into
// the task description the executor reads. It reads neutral prompt fields and
// writes the augmented description back through the active PromptContextExtractor
// so core/worker never sniffs the spec's (domain-specific) field layout.
//
// The result is the stage's own lease value, never the caller's: the stage's
// resolved engine, model and options are written onto it (applyStageSettings),
// and ADR 0022 section 2 forbids changing the parent lease for that.
func (w *WorkflowRunner) augmentLeaseForWorkflowPrompt(lease *executor.TaskLease, statePrompt string) *executor.TaskLease {
	if lease == nil {
		return nil
	}

	extractor := w.promptExtractor()
	fields := extractor.Extract(lease.TaskSpec)

	stageLease := *lease
	preamble := buildWorkflowPromptPreamble(lease.TaskID, fields.Title, fields.Description, fields.AcceptanceBlock, statePrompt)
	if preamble == "" {
		return &stageLease
	}

	augmentedDescription := prependWorkflowPrompt(fields.Description, preamble)
	stageLease.TaskSpec = extractor.Augment(lease.TaskSpec, lease.TaskID, fields.Title, augmentedDescription)
	return &stageLease
}

// BuildWorkflowPromptPreamble produces a structured task framing the agent
// reads BEFORE the description body. Format mirrors the agent-onboarding
// doc's task framing — title-first so the model knows the goal, then a
// domain-owned pre-rendered block, then the SCOPE fence to constrain blast
// radius, then per-state prompt context (e.g. revision findings).
//
// It is exported (and domain-neutral) so a PromptContextExtractor
// implementation living outside core can render byte-identical preambles when
// it needs to inject them itself.
//
// The description itself is appended after a "---" separator by
// PrependWorkflowPrompt.
func BuildWorkflowPromptPreamble(taskID, title, description, acceptanceBlock, statePrompt string) string {
	return buildWorkflowPromptPreamble(taskID, title, description, acceptanceBlock, statePrompt)
}

func buildWorkflowPromptPreamble(taskID, title, description, acceptanceBlock, statePrompt string) string {
	var b strings.Builder

	if title != "" {
		b.WriteString("# Task: ")
		b.WriteString(title)
		b.WriteString("\n\n")
	}

	if block := strings.TrimSpace(acceptanceBlock); block != "" {
		b.WriteString(block)
		b.WriteString("\n\n")
	}

	b.WriteString(workflowScopeFence)
	b.WriteString("\n\n")
	fmt.Fprintf(&b, "Assigned Task ID: %s\n", taskID)
	if title != "" {
		fmt.Fprintf(&b, "Assigned Task Title: %s\n", title)
	}

	paths := deriveWorkflowScopePaths(description)
	if len(paths) > 0 {
		b.WriteString("Likely In-Scope Files/Packages:\n")
		for _, path := range paths {
			fmt.Fprintf(&b, "- %s\n", path)
		}
	}

	if trimmed := strings.TrimSpace(statePrompt); trimmed != "" {
		b.WriteString("\n")
		b.WriteString(trimmed)
		b.WriteString("\n")
	}

	return strings.TrimSpace(b.String())
}

// PrependWorkflowPrompt joins a preamble and a description with the canonical
// "---" separator. Exported so an out-of-core PromptContextExtractor can build
// byte-identical augmented descriptions.
func PrependWorkflowPrompt(description, preamble string) string {
	return prependWorkflowPrompt(description, preamble)
}

func prependWorkflowPrompt(description, preamble string) string {
	description = strings.TrimSpace(description)
	preamble = strings.TrimSpace(preamble)
	if preamble == "" {
		return description
	}
	if description == "" {
		return preamble
	}
	return preamble + "\n\n---\n\n" + description
}

func deriveWorkflowScopePaths(description string) []string {
	matches := scopePathPattern.FindAllString(description, -1)
	if len(matches) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(matches))
	paths := make([]string, 0, len(matches))
	for _, match := range matches {
		match = strings.Trim(match, "().,;:'\"")
		if _, ok := seen[match]; ok {
			continue
		}
		seen[match] = struct{}{}
		paths = append(paths, match)
	}
	slices.Sort(paths)
	return paths
}
