# Applying Gate Analysis: Systematic Pipeline Improvement Through Compositional Verification Theory

**Origin**: Migrated from sqlite-mcp (2026-02-22). This is the foundational research that explains *why* weft's verification pipeline exists and how to diagnose pipeline reliability problems.

## Abstract

We apply the Gate Analysis framework -- a compositional verification theory for LLM agent pipelines -- to a production autonomous software development pipeline. Using the framework's formal vocabulary (assumption sets, elimination sets, overlap ratio, upstream amplification), we diagnose five specific reliability problems, predict their relative impact, and implement three targeted interventions. This paper demonstrates that Gate Analysis is not merely descriptive but prescriptive: the theory's predictions directly dictate which interventions to prioritize and where to place them.

## 1. Introduction

Gate Analysis claims to be an engineering tool, not just a descriptive framework. Its theorems should translate directly into design decisions. If the theory is sound, applying it systematically should produce measurable reliability improvements.

The system under analysis is an autonomous software development pipeline where one LLM generates work products (plans, designs, code) and another LLM validates them through mandatory review gates. Key empirical findings motivating this work (from 97 days, 5,109 gate checks, 1,450 genuine rejections, 165 shipped releases):

1. **31% recovery rate after rejection** -- agents that receive a NEEDS_REVISION verdict successfully revise their work only 31% of the time
2. **Stalled pipeline states** -- tasks accumulate in intermediate statuses despite having passed review

Both phenomena are unexplained by error taxonomy alone. Gate Analysis provides the vocabulary to diagnose both.

## 2. System Architecture: Gate Inventory

### 2.1 The Four Gates

**Gate 0: Plan Review (Release-Level)**
- Scope: Strategic -- evaluates task decomposition, dependency structure, walking skeleton compliance
- Observed rejection rate: 61% (highest of all gates)
- Elimination set: Missing requirements, unclear task scope, missing dependencies, absent walking skeleton

**Gate 1: Design Store (Task-Level)**
- Scope: Structural -- validates task existence, stores design document
- Observed rejection rate: ~0% (write gate, not verification gate)
- Elimination set: {} (empty -- this was Problem #5)

**Gate 2: Design Review (Task-Level)**
- Scope: Tactical -- evaluates architectural soundness, YAGNI compliance, completeness
- Two-phase: Phase 1 structural check (fast model), Phase 2 detailed review (reasoning model, only if Phase 1 returns NEEDS_REVISION)
- Observed rejection rate: 37.4%
- Elimination set: Architectural flaws, YAGNI violations, missing edge case handling

**Gate 3: Code Review (File-Level)**
- Scope: Operational -- evaluates security, code quality, performance, testing
- Observed rejection rate: 39.5%
- Elimination set: Security vulnerabilities, code quality issues, performance problems
- Scope bound: Single file -- **cannot detect cross-file incoherence** (0% detection rate)

### 2.2 Pipeline Composition

```
Plan Review (release) -> Design Store (task) -> Design Review (task) -> Code Review (file)
        |                      |                      |                      |
  Strategic scope        Write-through          Tactical scope         Operational scope
  [E_0: requirements]   [E_1: {} empty]     [E_2: architecture]    [E_3: implementation]
```

### 2.3 Overlap Analysis

| Gate Pair | Overlap Ratio (omega) | Assessment |
|-----------|----------------------|------------|
| Plan <-> Design Review | ~0.1 (low) | Near-disjoint elimination sets |
| Design Review <-> Code Review | ~0.3 (moderate) | Both evaluate quality at different abstraction levels |
| Plan <-> Code Review | ~0.05 (very low) | Ideal compositional benefit |

Low overlap means the gates check different things -- compositional benefit is maximized when omega approaches 0.

## 3. Diagnostic Phase: Five Problems Identified

Each diagnosis maps to a specific theorem or definition in the formal framework.

### 3.1 Problem 1: Severed Feedback Channel (Highest Impact)

**Theoretical basis**: A gate's elimination power is realized only if the revision loop can act on the elimination signal.

**Observation**: Review gates store detailed feedback, but when an agent claims a `needs_design` task, it receives only generic guidance -- not the reason for rejection. The feedback is written but never read.

**Prediction**: Without feedback, agents perform random-walk revision. The observed 31% recovery rate is consistent with this: roughly the probability of fixing the right issues by chance. Surfacing feedback should approximately double recovery rate.

**Resolution in weft**: `internal/mcp/tasks.go` captures pre-claim status. If the task was `needs_design`, the agent receives revision guidance directing it to retrieve the design and review feedback first (`revisionGuidance()` in `pattern_guidance.go`).

### 3.2 Problem 2: Broken Assume/Guarantee Contract at Gate 2 (High Impact)

**Theoretical basis**: Pipeline composition requires that each gate's guarantees satisfy the next gate's assumptions.

**Observation**: Design review returned APPROVED but performed no status transition. Tasks remained in `design_ready` instead of advancing to `ready_for_implementation`. The upstream amplification chain was severed at the design->code boundary.

**Resolution in weft**: `internal/mcp/designs.go:applyDesignReviewTransition()` auto-transitions: APPROVED -> `ready_for_implementation`, NEEDS_REVISION -> `needs_design`.

### 3.3 Problem 3: Overly Aggressive Acceptance Set at Gate 3 (Moderate Impact)

**Theoretical basis**: The liveness constraint states an overly tight acceptance set wastes compute and, combined with low recovery rate, creates unrecoverable rejection loops.

**Observation**: Code review returned NEEDS_REVISION for ANY finding including `info` level. False rejections compound with the 31% recovery problem -- each false rejection has a 69% chance of creating an unrecoverable loop.

**Resolution in weft**: Gate scoring model uses severity-weighted penalties with a configurable disposition threshold, not binary pass/fail on any finding.

### 3.4 Problem 4: No Revision Loop Detection (Moderate Impact)

**Theoretical basis**: The liveness constraint implies a maximum useful number of revision cycles. Past that bound, continuing wastes compute with zero probability of success.

**Observation**: No code tracked consecutive rejections. Agents could loop infinitely.

**Resolution in weft**: Poison task detection -- 3+ agent failures on the same task triggers auto-escalation to human (CrashLoopBackOff pattern). Documented in agent-supervision.md.

### 3.5 Problem 5: Empty Elimination Set at Gate 1 (Low Impact)

**Theoretical basis**: A gate with an empty elimination set contributes nothing to pipeline reliability.

**Observation**: Design Store only validated JSON parsing, not structural content. It accepted `{"foo": "bar"}` as a valid design.

**Resolution in weft**: `plugins/weft-local/gates/design/` validates required sections (`problem_analysis`, `proposed_solution`, `implementation_plan`) before accepting.

## 4. Prediction Phase: Impact Ranking

| Rank | Problem | Intervention | Predicted Effect |
|------|---------|-------------|-----------------|
| 1 | Severed feedback | Surface review feedback on claim | ~2x recovery rate improvement |
| 2 | Broken contract | Restore design review auto-transition | Eliminate stalled `design_ready` tasks |
| 3 | Aggressive threshold | Calibrate code review severity | Reduce false rejection rate |
| 4 | No loop detection | Implement revision counter + escalation | Prevent tail-distribution waste |
| 5 | Empty elimination set | Add structural pre-check to design store | Faster feedback, reduced Gate 2 load |

All five are now resolved in the weft architecture (see Section 3 for resolution notes).

## 5. Discussion

### 5.1 Theory as Engineering Tool

Each problem was identified by asking a specific question derived from the formal framework:

1. "Does each gate's feedback reach the producer?" (feedback channel)
2. "Does each gate honor its guarantee?" (assume/guarantee contracts)
3. "Is the acceptance set appropriately calibrated?" (liveness constraint)
4. "Is there a bound on revision cycles?" (liveness bound)
5. "Is the elimination set non-empty?" (deterministic verification)

These questions are mechanical -- any practitioner can ask them about their own pipeline.

### 5.2 The Overlap Ratio as Design Metric

When adding a new gate, estimate its overlap with existing gates. A gate with high overlap (omega > 0.7) provides diminishing returns regardless of its individual accuracy.

### 5.3 The Feedback Channel as Bottleneck

The most surprising finding: the pipeline's primary bottleneck was not any gate's verification power but the feedback channel between gates and producers. All four gates produced high-quality feedback that was stored durably but never delivered.

The effective elimination power of a gate is the product of its elimination set and the feedback channel's delivery rate. A gate that eliminates 90% of errors but delivers feedback with 5% reliability has an effective elimination rate of 4.5% per revision cycle.

### 5.4 Cross-Repository Findings

Applying the diagnostic to both sqlite-mcp and weft revealed that weft's service-layer architecture (with explicit validation at the service boundary) naturally encourages deterministic pre-checks, while sqlite-mcp's tool-layer architecture did not. Architecture influences where deterministic verification naturally emerges.

## Appendix A: Gate Definitions (Formal)

For each gate G_i:

- A_i = assumption set (what the gate expects as input)
- E_i = elimination set (what the gate rejects)
- G_i = A_i \ E_i (what passes through)

**Composition**: G_0 >> G_1 >> G_2 >> G_3, where >> denotes pipeline composition and G_i's guarantees satisfy G_{i+1}'s assumptions.

**Key metric**: omega (overlap ratio) between gate pairs. Low omega = high compositional benefit.

## Appendix B: Measurement Queries

### Recovery Rate
```sql
SELECT
  outcome,
  COUNT(*) as total,
  SUM(CASE WHEN next_outcome = 'APPROVED' THEN 1 ELSE 0 END) as recovered
FROM (
  SELECT
    outcome,
    LEAD(outcome) OVER (PARTITION BY task_id ORDER BY reviewed_at) as next_outcome
  FROM review_results
  WHERE outcome IN ('NEEDS_REVISION', 'APPROVED')
)
GROUP BY outcome;
```

### Stalled Tasks
```sql
SELECT t.id, t.title, t.status, t.updated_at
FROM tasks t
JOIN review_results r ON r.task_id = t.id
WHERE t.status = 'design_ready'
  AND r.outcome = 'APPROVED'
  AND r.reviewed_at > t.updated_at;
```
