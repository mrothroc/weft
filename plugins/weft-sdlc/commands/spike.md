---
description: Scaffold a time-boxed spike for the stated technical question.
argument-hint: "<question> [--time-box <duration>]"
---

# /spike

Create `SPIKE.md` (or `spike-<slug>.md` if the user names it) in the
current directory with the canonical spike scaffold for a specific
technical uncertainty.

## Inputs

- **Question** (free text after `/spike`): the one specific technical
  uncertainty being resolved. The question must be falsifiable — the
  spike's outcome should be a concrete decision, not a feeling.
- **--time-box <duration>** (optional, default `2d`): a strict limit.
  Typical range is 1–3 days; absolute max is 5 days. If the spike
  exceeds the time box, escalate; do not extend silently.

## What to do

1. Apply the `walking-skeleton-vs-spike` skill: confirm a spike is
   the right shape. If the dominant risk is integration rather than a
   specific technical question, propose `/skeleton` instead and stop.
2. Produce a spike scaffold with these elements, in this order:
   - **Question** — the falsifiable uncertainty being resolved.
   - **Time box** — the strict limit and the absolute deadline.
   - **Success criteria** — what makes the spike "done" (the question
     answered with evidence).
   - **Deliverable** — the decision and the data that supports it.
     Spike code is throwaway; the deliverable is the answer.
   - **Next steps** — explicit options: Proceed (build the walking
     skeleton with this approach), Pivot (alternative approach),
     Escalate (need more help), Abandon (approach not viable).
3. Add a Notes / Findings section the agent updates as the spike
   progresses.
4. Save the file. Print a short summary: file path, time-box
   deadline, the question.

## Anti-pattern guard

A spike whose code is shipped is no longer a spike. If the work is
likely to land in production, treat it as a walking skeleton from
the start: real implementations, tests, integration. Use `/skeleton`
instead. Do not let "throwaway" become an excuse to skip quality.

## Notes

- The spike's output is a *decision*, not a feature. Resist the urge
  to grow scope while the time box is open.
- Capture rationale alongside the decision so future readers
  understand why this approach won (or lost).
- For weft-managed projects, the spike's outcome may warrant a
  durable record — see `weft docs get --topic design-documents`.
