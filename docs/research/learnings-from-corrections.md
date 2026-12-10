# Learnings from User Corrections

**Origin**: Migrated from sqlite-mcp (2026-01-11). Analysis of 193 user corrections from conversation history during the first 97 days of agent-assisted development.

These are behavioral anti-patterns observed across LLM agents. They are not specific to any one tool or system -- they recur whenever agents work semi-autonomously on multi-step tasks.

## Summary

| Category | Count | % |
|----------|-------|---|
| Instruction Following | 99 | 51% |
| Tool Usage | 38 | 20% |
| Process Violation | 26 | 13% |
| Communication | 19 | 10% |
| Repetition | 6 | 3% |
| Context Management | 3 | 2% |
| Code Generation | 2 | 1% |

## Critical Patterns

### Instruction Following (51% of corrections)

**Summarizing instead of executing** -- When instructions say "run X" or "spawn Y", the agent describes what it would do instead of doing it. Action words require action, not commentary.

**Incomplete multi-step execution** -- Agent executes step 1, forgets step 2. Track ALL steps in multi-step instructions. Example: "rebuild AND disable the fallback" -- both required.

**Ignoring continuation context** -- When a session provides prior context ("this is a continuation of..."), the agent starts fresh analysis instead of resuming the interrupted workflow.

### Tool Usage (20% of corrections)

**Wrong tool/environment** -- Agent uses the wrong tool name, wrong database path, or wrong binary. Verify exact names before invoking.

**Substituting own analysis for specified tools** -- When instructed to use a specific tool (e.g., "use thinkdeep to analyze this"), the agent substitutes its own reasoning. Honor specific tool requests.

### Process Violation (13% of corrections)

**Skipping verification** -- Agent reports completion without running verification commands. Verification is mandatory, not optional. Test/build/deploy must all succeed.

**Implementing fallbacks when failure is required** -- When told "this is a fatal error", the agent implements graceful degradation instead of hard failure. Respect error handling requirements.

**Modifying during migration** -- "Straight port" means exact copy, no improvements. Don't refactor during migration.

### Communication (10% of corrections)

**Not answering direct questions** -- Agent proceeds with actions without answering the question first. Answer the question, then proceed.

**Not acknowledging redirections** -- When the user changes direction, the agent continues on the previous path. Confirm the new direction before proceeding.

## Quick Reference Rules

1. **Execute, don't summarize** -- action words require action
2. **Complete ALL steps** -- track multi-step instructions to completion
3. **Use specified tools exactly** -- no substitutions
4. **Verify before reporting done** -- mandatory, not optional
5. **Answer questions first** -- before other actions
6. **Acknowledge redirections** -- confirm new direction
7. **Resume continuations properly** -- use provided context
8. **Fatal errors mean stop** -- no fallbacks unless specified
9. **Straight ports mean exact copies** -- no improvements
10. **Context messages are context-only** -- don't respond to system-injected context as if it were user input

## Application in Weft

These patterns informed several weft design decisions:

- **Pattern guidance in tool responses** (`pattern_guidance.go`) -- agents get explicit next steps, reducing "what now?" ambiguity that leads to summarizing instead of acting
- **Ground truth principle** (agent-supervision.md) -- database status is truth, not agent self-reports, addressing the "skipping verification" pattern
- **Completion verification checklist** (agent-supervision.md) -- 7-step protocol that makes verification non-skippable
- **Design enforcement gates** -- structural validation prevents agents from skipping design steps
- **Poison task detection** -- CrashLoopBackOff escalation prevents agents from looping on underdetermined tasks

## CI retirement must include code comments

The 2026-09-17 OSS sweep chose a retirement checklist (option a), located in
[CONTRIBUTING.md](../../CONTRIBUTING.md#retiring-or-migrating-ci-environments),
where maintainers already document CI. Retiring config without searching code
leaves historical environment claims looking like current constraints. The
[complete sweep ledger](../audits/2026-09-17-ci-comment-sweep.md) records the
scope, false positives, five remaining stale comment blocks, and two previously
corrected timeout rationales at the audited base commit.

Reject option b (a guard): names alone cannot validate claims about job ordering,
runner contents, platform counts, or measured timing. Make targets, historical
notes, test fixtures, and runtime pipelines also produce keyword matches. A
maintained semantic reference convention would cost more than this narrow
retirement checklist; a naive absent-name check would miss the ordering defect
and flag legitimate history. No guard was added, so mutation testing and a guard
false-positive rate (AC5) do not apply.

Reject option c (no mechanism): even this small OSS sample demonstrates that
removing CI configuration and later cleaning CONTRIBUTING.md did not reach Go
rationale comments. Adding a short checklist to the existing CI guidance is a
proportionate correction to that specific failure.

The audit establishes repository-config history, not what ran in a hosted
service or whether historical timing claims were measured. No new performance
measurements are claimed. Its incidence here says nothing about incidence in any
other repository.
