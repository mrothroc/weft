---
description: Scaffold a walking-skeleton plan with explicit "real implementations only" reminders.
argument-hint: "<feature> [--task <id>]"
---

# /skeleton

Create or update `PLAN.md` in the current directory shaped as a
**walking skeleton** plan — the simplest end-to-end real
implementation across the architectural layers, deployable through
the real CI/CD pipeline.

## Inputs

- **Feature** (free text after `/skeleton`): the feature or system
  whose first end-to-end slice we are building.
- **--task <id>** (optional): a weft task ID. When set, run
  `weft tasks get <id>` and integrate the task's metadata.

## What to do

1. Apply the `walking-skeleton-vs-spike` skill: confirm the dominant
   risk is integration. If the dominant risk is a specific technical
   question, propose `/spike` instead and stop.
2. Apply the `plan-structure` skill, then specialize each section
   for walking-skeleton constraints:

   - **Objective** — name the smallest end-to-end slice that touches
     every architectural layer the production system will (UI ->
     API -> DB; agent -> queue -> worker -> result; etc.).
   - **Current State Assessment** — name each layer and its current
     state (does the layer exist? is the seam in place?).
   - **Success Criteria** — the slice is deployable through real
     CI/CD; it serves a real (not faked) record; it uses real auth;
     a real user can exercise it end-to-end.
   - **Technical Design** — explicitly name the real implementations
     chosen for each layer. **No mocks.** No stubs. No placeholders.
     The simplest real DB call, the simplest real auth, the simplest
     real deploy. If something is genuinely impossible to do real on
     day one, name it explicitly and capture a follow-up task.
   - **Implementation Steps** — one or two steps per architectural
     layer, each with a `Verify:` line. Steps walk through the
     layers in order; the slice is "done" when every step is green.
   - **Monitoring and Alerting** — even a walking skeleton has logs
     and a basic dashboard. Name them.
   - **Security Considerations** — auth on day one, even if it is
     the simplest possible scheme. No "we'll add auth later".

3. Annotate the plan with explicit "real implementations only"
   markers at the top of the Technical Design and Implementation
   Steps sections. Reviewers should be able to grep `mock` or `stub`
   and find no hits in this file.

4. Save `PLAN.md`. Print a short summary: file path, number of
   layers walked through, deploy target.

## Anti-pattern guard

A walking skeleton with mocks is not a walking skeleton — it is a
prototype with a misleading name. If you find yourself reaching for a
mock or a fake, stop. Either:

- Swap in the simplest real implementation; or
- Reduce scope until every layer can be real.

Reducing scope is preferred. A walking skeleton that touches three
layers for real beats one that touches five layers with mocks.

## Notes

- The first walking skeleton can do almost nothing — display one
  record from a real database, behind real auth, deployed by real
  CI. That's the point. It proves the architecture works end-to-end.
- Once the skeleton walks, every subsequent feature is a vertical
  slice through the same proven layers.
- See the `objective-verification` skill for the evidence each
  `Verify:` line should produce as the steps complete.
