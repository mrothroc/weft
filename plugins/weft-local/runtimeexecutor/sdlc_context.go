package runtimeexecutor

import (
	"fmt"
	"strings"

	"wefthq.dev/weft/plugins/weft-local/workflow"
)

const (
	WeftLocalProjectKey      = "weft-local.project"
	WeftLocalReleaseKey      = "weft-local.release"
	WeftLocalDesignKey       = "weft-local.design"
	WeftLocalDependenciesKey = "weft-local.dependencies"
	// WeftLocalAcceptanceCriteriaKey aliases the canonical constant owned by
	// the workflow package (the task-spec shape owner) so the hydrator writes
	// the same context.extra key the prompt-context extractor reads.
	WeftLocalAcceptanceCriteriaKey = workflow.AcceptanceCriteriaExtraKey
	WeftComplexitySignalKey        = "weft.complexity_signal"
)

// AgentGuide describes the supplied context and the runtime's status ownership.
const AgentGuide = `The task, its acceptance criteria and relevant project context are supplied
above in this prompt. Relevant decisions are included when available.

Do not try to change the task's status yourself; the worker runtime completes it
after gate evaluation. Your job is to produce the work; the gates verify it.`

type ProjectContext struct {
	Name        string
	Description string
}

func (c ProjectContext) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Project Context\n- **Project**: %s\n", c.Name)
	if c.Description != "" {
		fmt.Fprintf(&b, "- **Description**: %s\n", c.Description)
	}
	return b.String()
}

type ReleaseContext struct {
	Name        string
	Description string
	Status      string
}

func (c ReleaseContext) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Release Context\n- **Release**: %s (%s)\n", c.Name, c.Status)
	if c.Description != "" {
		fmt.Fprintf(&b, "- **Description**: %s\n", c.Description)
	}
	return b.String()
}

type DesignContext struct {
	Content        string
	ReviewFeedback string
}

func (c DesignContext) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "## Design Document\n%s\n", c.Content)
	if c.ReviewFeedback != "" {
		fmt.Fprintf(&b, "## Review Feedback\n%s\n", c.ReviewFeedback)
	}
	return b.String()
}

type DependencyInfo struct {
	TaskID string
	Title  string
	Status string
}

func (d DependencyInfo) String() string {
	return fmt.Sprintf("## Dependencies\n- **%s** (%s): %s\n", d.Title, d.TaskID, d.Status)
}

type Dependencies []DependencyInfo

func (deps Dependencies) String() string {
	if len(deps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("## Dependencies\n")
	for _, dep := range deps {
		fmt.Fprintf(&b, "- **%s** (%s): %s\n", dep.Title, dep.TaskID, dep.Status)
	}
	return b.String()
}

var (
	_ fmt.Stringer = ProjectContext{}
	_ fmt.Stringer = ReleaseContext{}
	_ fmt.Stringer = DesignContext{}
	_ fmt.Stringer = DependencyInfo{}
	_ fmt.Stringer = Dependencies{}
)
