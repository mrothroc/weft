---
description: Scaffold a 7-section PLAN.md for the stated objective.
argument-hint: "<objective> [--task <id>]"
---

# /plan

Create or update `PLAN.md` in the current directory using the
canonical 7-section template.

## Inputs

- **Objective** (free text after `/plan`): one-sentence statement of
  what we're trying to accomplish.
- **--task <id>** (optional): a weft task ID. When set, run
  `weft tasks get <id>` and pull the task title, description, and
  acceptance criteria into the relevant sections.

## What to do

1. If `PLAN.md` already exists in the current directory, ask the user
   whether to overwrite, append, or abort. Do not silently overwrite.
2. Decide methodology BEFORE filling in sections — apply the
   `walking-skeleton-vs-spike` skill. If the user's objective implies
   a specific technical question rather than integration, propose a
   `/spike` instead and stop.
3. Apply the `plan-structure` skill: produce a `PLAN.md` with the
   seven sections (Objective, Current State Assessment, Success
   Criteria, Technical Design, Implementation Steps, Monitoring and
   Alerting, Security Considerations).
4. Each Implementation Step must include a `Verify:` line naming the
   command or evidence that proves the step is complete. Without
   per-step verification, the plan is incomplete — see the
   `objective-verification` skill.
5. Save `PLAN.md` to the current directory.
6. Print a short summary: file path, number of steps, methodology
   used.

## Notes

- Keep the plan short. A first plan with three concrete steps beats
  a sprawling first plan that tries to predict everything.
- The plan is a living document — return to it as steps complete and
  paste the verification evidence inline.
- For weft-managed projects, call `weft docs get --topic release-planning`
  and `weft docs get --topic acceptance-criteria` if the plan needs to
  satisfy weft's release-lifecycle conventions.
