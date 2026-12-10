# Workflow Guidance Pattern

**Origin**: Migrated from sqlite-mcp. This documents the `PatternGuidance` struct used in `internal/mcp/pattern_guidance.go`.

## Overview

The Workflow Guidance pattern is a standardized data structure returned by MCP tools to provide agents with clear, actionable next steps after an operation completes. Instead of leaving agents wondering "what now?", it provides structured guidance that reduces random-walk behavior and enables directed workflows.

### Core Principle

Instead of just reporting success or failure, tools return a structured `PatternGuidance` object that tells the agent exactly what happened, what the result means, and what to do next. This is the "oracle channel" -- the mechanism through which the platform guides agent behavior.

## Technical Specification

### PatternGuidance Struct

```go
type PatternGuidance struct {
    NextStepRequired      bool     `json:"next_step_required"`
    StepNumber            int      `json:"step_number"`
    TotalSteps            int      `json:"total_steps"`
    RequiredActions       []RequiredAction `json:"required_actions"`
    Guidance              string   `json:"guidance"`
    SuggestedCommitMessage string  `json:"suggested_commit_message,omitempty"`
}

type RequiredAction struct {
    Tool        string `json:"tool"`
    Description string `json:"description"`
}
```

### Field Reference

| Field | Type | Purpose |
|-------|------|---------|
| `NextStepRequired` | `bool` | Indicates if workflow continues -- most critical field for automation |
| `StepNumber` | `int` | Current step (1-based) |
| `TotalSteps` | `int` | Total workflow steps (0 for open-ended workflows) |
| `RequiredActions` | `[]RequiredAction` | Next actions with tool names and descriptions |
| `Guidance` | `string` | Human-readable explanation with context and reasoning |
| `SuggestedCommitMessage` | `string` | Pre-formatted commit message (optional) |

## Use Cases

### Use Case A: Status-Based Guidance

For tools that manage stateful entities (tasks, releases, designs). The guidance varies based on the entity's current state.

**Key variant -- Pre-state guidance**: Some actions check entity state *before* performing the action. For example, `tasks action=claim` captures the task's pre-claim status to select guidance:
- `needs_design` -> revision guidance (retrieve feedback, then revise)
- all others -> standard claim guidance

This pattern was introduced by gate analysis to address the "severed feedback channel" -- agents receiving revision tasks need to know *why* the task was sent back, not just that it was.

### Use Case B: Severity-Based Guidance

For analysis tools (code review, security scan). Guidance varies based on the highest severity finding:
- CRITICAL findings -> mandatory fix before proceeding
- WARNING findings -> create follow-up tasks
- No findings -> proceed to next pipeline stage

## Implementation in Weft

All guidance functions live in `internal/mcp/pattern_guidance.go`:

| Function | Trigger | Key Guidance |
|----------|---------|-------------|
| `claimGuidance()` | Task claimed | Log progress, begin work |
| `revisionGuidance()` | Claimed a `needs_design` task | Retrieve design + feedback first |
| `progressGuidance()` | Progress logged | Continue or complete based on % |
| `completionGuidance()` | Task completed | Suggested commit message |
| `completionWithReviewGuidance()` | Task completed (auto-review) | Review triggered automatically |
| `releaseTaskGuidance()` | Task released | Task available for re-claim |
| `releaseStatusGuidance()` | Release status updated | Status-specific next steps |
| `projectCreateGuidance()` | Project created | Create epics, tasks |
| `taskCreateGuidance()` | Task created | Claim or assign |

## Best Practices

### Writing Effective Guidance

- **Be specific and actionable** -- include tool names and parameters, not vague instructions
- **Use active voice** -- "Run `code action=review`" not "Code review can be performed"
- **Explain the why** -- briefly state why the next step matters
- **Progressive disclosure** -- list essential actions first, optional ones last

### When to Add Guidance

Add guidance when:
1. The operation is part of a multi-step workflow
2. The agent needs to know what to do next (not obvious from the result alone)
3. The next action can be expressed as a specific tool call

Skip guidance when:
1. The operation is terminal (no next step)
2. The next step is obvious from context
3. The tool is informational only (e.g., `docs action=get`)

## Relationship to Gate Analysis

The workflow guidance pattern is the *implementation* of the feedback channel concept from gate analysis. Gate Analysis (see `docs/research/gate-analysis-applied.md`) identified that the primary bottleneck in agent pipelines is not gate verification power but the feedback channel between gates and producers. The PatternGuidance struct is the mechanism that delivers this feedback.

Effective elimination power = gate elimination set x feedback delivery rate. Without guidance, agents perform random-walk revision (~31% recovery). With directed guidance, recovery rate approximately doubles.
