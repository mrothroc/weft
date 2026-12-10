---
name: plan-structure
description: >-
  Use when the user is starting a multi-step implementation task and
  there is no PLAN.md yet. Triggers on phrases like "let's plan this",
  "before we code", "draft a plan", "PLAN.md", "implementation plan",
  "plan first", or any request to scope a feature, fix, or refactor
  that takes more than a single trivial change. Walks the user through
  the canonical 7 sections (Objective, Current State, Success Criteria,
  Technical Design, Implementation Steps, Monitoring & Alerting,
  Security Considerations) and enforces objective verification criteria
  per implementation step.
---

# Author a 7-section PLAN.md

Use this skill before writing any implementation code for a multi-step
task. The artifact you produce is `PLAN.md` in the working directory.
The plan is a living document — keep it updated as steps complete.

## When to invoke

Invoke whenever the user opens with intent that implies more than a
trivial change:

- "Build / add / refactor / migrate / port X"
- "Plan this", "let's plan", "before we code", "implementation plan"
- A task description with more than one phase or multiple files in
  scope
- A task with `needs_design` status in a weft-managed project

For a one-line bug fix with a clear reproducer, skip to the
`tdd-cycle` skill instead. For a question about whether to start with
a walking skeleton or a spike, do that decision FIRST — see the
`walking-skeleton-vs-spike` skill — then come back here to fill in
the plan.

## The 7 sections

Every PLAN.md has these sections, in this order:

1. **Objective** — one clear sentence stating the goal.
2. **Current State Assessment** — what exists today; the starting
   point. File pointers, current behavior, known gaps.
3. **Success Criteria** — objectively measurable outcomes. How will we
   PROVE success? (Test names, log evidence, screenshots, gate
   verdicts.)
4. **Technical Design** — one-paragraph approach. Architecture in
   plain prose, alternatives considered briefly.
5. **Implementation Steps** — phased list of actions. **Each step has
   its own objective verification criteria.** Without per-step
   verification, the plan can claim "step done" without evidence.
6. **Monitoring and Alerting** — how will we see what's happening in
   production / staging? Logs, metrics, dashboards, paging policy.
7. **Security Considerations** — what are the security implications?
   Auth, secrets, blast radius, IAM, network exposure.

## Per-step verification (load-bearing rule)

Each implementation step must include an explicit **Verify:** line
naming the command or evidence that proves the step is complete.
Without this, "step done" is subjective.

```
- Step N: <action>
  Verify: <test name | command | log entry | API response | screenshot>
```

## Safeguard plans

For work addressing a foreseeable mistake, apply poka-yoke within these sections:
name the mistake and first harmful effect, the existing owner and invariant, and
how the check stays valid at the effect boundary. Plan invalid no-effect tests,
valid controls and mutation evidence, with explicit coverage limits and recovery.
Reconcile current implementation and existing tasks before adding new work.
`weft docs get --topic acceptance-criteria` contains the shared standard; these
instructions do not themselves enforce the planned boundary.

## Worked example: 3-step task

```markdown
# PLAN.md — Add `/healthz` endpoint to bff-service

## Objective
Expose a liveness probe at `GET /healthz` returning `200 OK` for the
bff-service so the load balancer can stop routing to dead instances.

## Current State Assessment
- bff-service has no health endpoint.
- Cloud Run uses port 8080 with the existing chi router in
  `services/bff-service/internal/server/router.go`.
- Other services (data-service) use the same pattern; their
  `/healthz` returns `{"status":"ok"}` with `application/json`.

## Success Criteria
- `curl -sf http://localhost:8080/healthz` returns HTTP 200.
- Response body is `{"status":"ok"}`.
- Unit test `TestHealthzReturns200` passes under `go test ./...`.
- Cloud Run deployment shows the new revision serving traffic with
  the configured health probe (post-deploy verification).

## Technical Design
Add a single handler `Healthz` in `internal/server/healthz.go`,
register it on the existing chi router. No DB calls, no external
deps — pure liveness, not readiness. Mirrors data-service's pattern.

## Implementation Steps
- Step 1: write `TestHealthzReturns200` in `healthz_test.go` —
  expects 200 + `{"status":"ok"}` JSON body.
  Verify: `go test ./internal/server/...` shows the new test FAILING
  (handler not yet registered).
- Step 2: implement `Healthz` handler, register on router.
  Verify: `go test -run TestHealthzReturns200 ./internal/server/...`
  passes.
- Step 3: deploy via CI/CD, attach health probe to Cloud Run service.
  Verify: `gcloud run revisions describe ... --format='value(status.healthCheckPaths)'`
  lists `/healthz`; `curl -sf https://bff.staging.example.com/healthz`
  returns 200.

## Monitoring and Alerting
- Cloud Run metric `request_count{path="/healthz"}` should never be
  zero while the revision serves traffic.
- Alert if `/healthz` 5xx rate > 1% over 5 minutes.

## Security Considerations
- `/healthz` is unauthenticated (per Cloud Run liveness convention).
- Body must contain no environment info, no secrets — just
  `{"status":"ok"}`. No version stamps.
- Endpoint must not perform DB calls (avoids creating a side channel).
```

## Hand-off

Once PLAN.md exists:

1. Save it at the repo root or task working directory.
2. Re-read each step's `Verify:` line — would a fresh agent be able to
   execute it without ambiguity? If not, tighten the language.
3. Begin implementation. Update the plan as steps complete; check off
   verification evidence inline.

## Doc pointers

If you're planning work in a weft-managed project, also call
`weft docs get --topic release-planning` for release-lifecycle conventions
and `weft docs get --topic acceptance-criteria` for the acceptance-criteria
format weft expects on tasks/releases.
