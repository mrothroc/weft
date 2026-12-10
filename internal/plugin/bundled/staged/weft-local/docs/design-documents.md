# Design Documents

The design stage is a verification stage in the pipeline. Its purpose is to materialize constraints before implementation begins, so that the design review can verify they are addressed. Write constraints explicitly so reviewers can compare the proposed behavior against them. Neither structural completeness nor a code-quality verdict proves that every requirement was considered.

Create technical design documents for tasks that require upfront design, then iterate through review until approved.

## When a Design Is Needed

- Tasks with `needs_design` status
- Complex features that touch multiple components
- Architecture changes or new integrations
- Any task where the implementation approach is non-obvious
- **Any task that references existing code** (port, migrate, adapt, match, follow the pattern of) — the design must enumerate the source artifacts and the constraints they impose

## Required Sections

A review-ready design must include all six sections as individual parameters.
On weft-local, creation permits a draft with at least one nonempty section; the
structural review requires all six. Other providers may validate earlier.

| Parameter | Purpose |
|-----------|---------|
| `problem_analysis` | Context, requirements, constraints, assumptions |
| `proposed_solution` | Approach, architecture, alternatives considered |
| `implementation_plan` | Phases, steps, deliverables |
| `technical_decisions` | Patterns, libraries, trade-offs |
| `testing_strategy` | Unit test and integration test approach |
| `risk_assessment` | Identified risks and mitigations |

Do NOT include a metadata section. The database manages metadata automatically.

## Creating a Design

Pass each section as a separate parameter:

```
{{invoke "designs" "create" "task_id" "\"<task_id>\"" "problem_analysis" "\"Users need to export project data as CSV...\"" "proposed_solution" "\"Add a streaming CSV endpoint at GET /projects/:id/export...\"" "implementation_plan" "\"Phase 1: Add CSV serializer. Phase 2: Wire endpoint. Phase 3: Integration test.\"" "technical_decisions" "\"Use encoding/csv from stdlib. Chunked transfer via http.Flusher.\"" "testing_strategy" "\"Unit: CSV headers and escaping. Integration: valid CSV for multi-task project.\"" "risk_assessment" "\"Memory: buffering if Flusher unsupported. Mitigation: assert at handler entry.\""}}
```

## Reference Constraints

When a task ports, adapts, or builds on existing code, the design must include a **reference constraints** section in the `problem_analysis` that lists:

1. **Source artifacts** — specific files or packages the work is derived from
2. **Critical behaviors** — impedance mappings, protocol details, retry logic, field transformations, or other behaviors that must be preserved
3. **Relevant KB decisions** — search the knowledge base (`{{invoke "knowledge" "search" "project_id" "\"<project_id>\"" "query" "\"<domain terms>\""}}`) for prior decisions in the task's domain and address each one

Ask the independent content reviewer to check these constraints against the source
and relevant decisions. On weft-local, the structural review checks for
references to a bounded set of matching human decisions in the task's project.
An unavailable search blocks the structural precondition. The independent
reviewer judges whether the design follows applicable decisions. For another
provider, report its actual review scope.

## Designing a safeguard

For foreseeable mistakes, apply poka-yoke (mistake-proofing) within the existing
sections; no extra schema fields are needed:

- `problem_analysis`: the concrete mistake and first harmful effect.
- `proposed_solution` and `technical_decisions`: the enforcing owner, invariant,
  real entry paths and concurrency fence, reusing existing mechanisms.
- `implementation_plan` and `testing_strategy`: invalid attempts with no-effect
  observations, valid controls and mutation evidence.
- `risk_assessment`: unavailable-evidence behavior, known coverage limits and
  authorized recovery or exceptions.

The shared authoring standard and examples are in
`{{invoke "docs" "get" "topic" "\"acceptance-criteria\""}}`.
A skill instruction is advice; do not present it as runtime authorization.

## Reviewing a Design

Submit the design through the active review provider. Check the scope of its
review and obtain independent content approval before implementation. A
structural result alone leaves the approval step outstanding.

```
{{invoke "designs" "review" "task_id" "\"<task_id>\""}}
```

If weft-local is the active review provider, use
`{{invoke "docs" "get" "topic" "weft-local:design-attestation"}}` for the structural
receipt and independent verdict procedure.

## Review Outcomes

Read back the design and task after the review. Verify approval of the current
design and confirm that the task state permits implementation. For revision,
read the findings and submit the updated design through the provider's review
procedure. If the provider requests a redesign, revisit the approach and seek
approval for the new design.

## Revision Loop

When a review returns NEEDS_REVISION:

1. Retrieve the current design and review feedback:
   ```
   {{invoke "designs" "get_by_task" "task_id" "\"<task_id>\""}}
   ```
2. Read the review findings. Address each finding in the revised design.
3. Update the design with revised content:
   ```
   {{invoke "designs" "update" "id" "\"<design_id>\"" "problem_analysis" "\"...\"" "proposed_solution" "\"...\""}} ...
   ```
4. Re-submit for review:
   ```
   {{invoke "designs" "review" "task_id" "\"<task_id>\""}}
   ```

Repeat the active review provider's approval procedure for the revised design.
Verify its approval before starting implementation.

## Common Mistakes

- Submitting a design for review without all six required sections (a local draft may be created, but is not review-ready)
- Ignoring review findings and re-submitting the same content (the review will return the same verdict)
- Adding a metadata section (the system manages this; your content should only contain the design sections)

## Design Is Context Primer — Keep Authorship With the Code

The design IS your context primer. Writing the design is what builds the understanding needed for correct implementation. Splitting design and implementation across separate agents loses that context.

**Same agent designs + implements.** The agent that authored the design and iterated through review carries the constraint-enumeration work directly into implementation. A different agent reading only the approved design has to re-derive the context — and any constraints that became part of the agent's mental model during review but didn't land in the document text are lost.

**If you delegate the implementation, you have delegated the primer. Whoever writes the code writes the design, claims the task, and carries it through review.** This includes spawned subagents, external executors (`codex` via `clink`, `gemini`, and similar tools), and any other hand-off of the code-writing step.

An executor is not exempt because the coordinator calls it a tool: its separate context window is a different head. This rule follows where the code is written, not the number of top-level agents the coordinator spawned.

If the original author is genuinely unavailable because they crashed, timed out, or were reassigned, an audited handoff is the sanctioned exception. Follow `{{invoke "docs" "get" "topic" "agent-workflow-gates"}}` for the claim-time procedure.

### What actually enforces this

The boundary that is enforced is **approved design before IMPLEMENTATION**, not
before the work session. `needs_design` is a claimable state whose executor
action is design, so the claimed session legitimately CONTAINS the design work.

In the bundled weft-local plugin, the claim-time prerequisite policy admits or
refuses work based on the governing process definition's current state and
requires the task's release to be in progress, and the
`approved_design_if_required` precondition on `claimed → in_progress` refuses
implementation without an approved design when one is required. Another
installed plugin may enforce more; read its own documentation.

weft-local does not compare a primer's attachment timestamp against the work
session's start timestamp, and `{{invoke "tasks" "claim"}}` attaches no primer
reference. An earlier version of this document said otherwise; it was wrong,
and operators relied on it.

Writing the design AFTER you started implementing still defeats the purpose —
the review is the only step that catches missing constraints before code exists
— but that is a discipline you keep, not a timestamp the product checks.

### Reading provenance status

`{{invoke "auth" "status"}}` and `{{invoke "worker" "list" "view" "\"registry\""}}` surface work-session
provenance ONLY when the active plugin implements the provenance capability
(weft-local does). A plugin that does not returns no `provenance` array, no
`primer_status`, and no `policy_owner`. **Their absence is not evidence that
primer ordering passed.**

See `{{invoke "docs" "get" "topic" "agent-workflow-gates"}}` for the field reference, the
canonical PrimerStatus value set, an explicit list of what is and is not
enforced today.
