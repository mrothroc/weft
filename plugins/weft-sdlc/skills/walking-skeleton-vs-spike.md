---
name: walking-skeleton-vs-spike
description: >-
  Use when the user is starting a new project, feature, or
  architectural change and the path forward is uncertain. Triggers on
  phrases like "where do I start", "spike", "prototype", "POC",
  "walking skeleton", "end-to-end first", "is this even possible",
  "can this approach work", or any question about the right shape of
  the first iteration. Asks the decision question — what is the
  biggest risk or uncertainty right now — and routes to walking
  skeleton (default, integration risk) or spike (specific technical
  question, time-boxed).
---

# Walking skeleton vs spike

Use this skill when the user is about to start a new project, feature,
or architectural change. Pick the methodology BEFORE drafting a plan
— the choice shapes the plan.

## The decision question

Ask the user — and yourself:

> **What is the biggest risk or uncertainty we face right now?**

The answer routes to one of two methodologies.

## Walking skeleton (default)

Choose when the dominant risk is in **integration**: between
components (UI → API → DB), through the deployment pipeline, or in the
end-to-end behavior of the system as a whole.

A walking skeleton is the simplest possible end-to-end implementation
that:

1. Connects the major architectural layers.
2. Can be built, tested, and deployed through your real CI/CD pipeline.
3. Provides a stable foundation for incremental feature work.
4. Is **production-intent** code — not throwaway.
5. Uses **REAL implementations**, not mocks, stubs, or placeholders.

The first walking skeleton might display one record from a real
database via a real auth-protected endpoint, deployed to staging by
the real pipeline. It does almost nothing — but it does it the way
the production system will.

If you find yourself reaching for a mock, you are NOT building a
walking skeleton. Stop, swap in the simplest real implementation, and
keep going.

## Spike (targeted risk reduction)

Choose when the dominant risk is a **specific technical question** the
team cannot answer without code:

- "Can this technology even do what we need?"
- "Which approach meets our latency / memory / cost target?"
- "Does this API support the exact behavior our requirements imply?"
- "What's the right algorithm or library for this problem?"

A spike is **time-boxed** (typically 1–3 days, 5 absolute max) and
**produces a decision**, not a feature. The code is throwaway. The
deliverable is the answer to the question plus the rationale.

### Spike structure

Every spike has these explicit elements:

- **Question** — the one specific uncertainty being resolved.
- **Time box** — strict limit; if exceeded, escalate, do not extend.
- **Success criteria** — what makes the spike "done" (the question
  answered with evidence).
- **Deliverable** — the decision and the data that supports it.
- **Next steps** — Proceed (build the walking skeleton with this
  approach), Pivot (alternative approach), Escalate (need more help),
  or Abandon (approach not viable).

## Comparison

| Aspect      | Walking Skeleton                            | Spike                              |
|-------------|---------------------------------------------|------------------------------------|
| Purpose     | Reduce integration risk                     | Reduce technical risk              |
| Deliverable | Minimal working software                    | Knowledge / decision               |
| Code fate   | First version of the production system      | Throwaway                          |
| Timeframe   | Can span an entire iteration                | Strictly time-boxed (days)         |
| Scope       | Broad, all architectural layers             | Narrow, one specific question      |
| Mocks?      | **No** — real implementations only          | OK — speed > realism for spikes    |

## Decision shortcuts

- New project, no integration proven yet → **walking skeleton**.
- New feature inside an existing system → **walking skeleton** (the
  first vertical slice).
- Picking between two libraries / approaches → **spike**.
- "Is this even possible?" → **spike**.
- Pipeline / IaC change with no behavior change → **walking skeleton**
  (the pipeline IS the integration).
- A cross-team integration where you control one side → **walking
  skeleton** through to the boundary, **spike** for the foreign side
  if you don't yet trust its contract.

## Anti-pattern: the "spike that became production"

A spike whose code is shipped is no longer a spike — it's a
walking skeleton with a worse name. If the spike's code is going to
production, treat it as a walking skeleton from the start: write the
tests, use real implementations, pay the integration cost. Do not let
"throwaway" become an excuse to skip quality.

## Hand-off

Once the decision is made:

- Walking skeleton → fill in PLAN.md with the 7-section template,
  with implementation steps that walk through each architectural
  layer once, using real (not mocked) components.
- Spike → write a short spike scaffold (question, time box, success
  criteria, deliverable, next steps) and start the time box. Do not
  fill in a 7-section PLAN.md until the spike's outcome is known.

The `plan-structure` skill picks up from here.
