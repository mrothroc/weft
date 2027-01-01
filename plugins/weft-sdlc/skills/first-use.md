---
name: first-use
description: >-
  Help a user start using Weft in a repository and complete their first
  verified task. Use for "get started with Weft", "set up Weft for this
  project", or "first useful result". For an already assigned task,
  use the agent-onboarding documentation instead.
---

# First useful result with Weft

Read `weft docs get --topic first-use` and follow the matching setup path.
The goal is one useful change with a task record and inspected verification
results, not just installation or a list of available tools.

Reuse a matching project. Keep CLI and MCP pointed at the same absolute local
store. Start with the existing assistant; workers are a later option, not a
prerequisite. Do not change an existing provider or client configuration without
checking the user's intended scope.

## Where Weft Fits

Weft sits below a team tracker. A ticket in GitHub Issues, Linear, or Jira
carries the feature, its benefit and team triage; one ticket becomes one weft
release (or an epic), whose tasks, ordering, acceptance criteria and evidence
stay with the implementers. Size the ticket before planning: one release, a
release train, or a one-off job. Plan size and execution are separate choices:
a one-off job or a release task can run through foreground ad hoc dispatch
(`weft tasks dispatch --placement adhoc`), a pool worker, or you/another agent.
Judge ad hoc's value by what the user has installed and logged in; apply
`weft docs get --topic release-planning` § "Choose An Engine For Ad Hoc
Dispatch" and run the § "Before Your First Ad Hoc Run" checklist before the
first run. Link the work back with a `ticket:<system>:<id>` release label — for
example `ticket:github:owner/repo#123` or `ticket:linear:ABC-123` — and find a
ticket's releases with `weft releases list --label`. Do not import tickets as
tasks or export weft tasks as tickets; there is no tracker sync.

Choose a small real task with the user, record its acceptance criteria, claim it
as the implementing agent, implement, run the checks, and record actual evidence.

If the task requires a design, remember that weft-local's bundled `designs review`
is structural only — it reports `status_transition` null and never approves. Supply
the judged review with an independent reviewer (a spawned agent that is neither the
design's author nor the task's current claimant, or the human) and record it:

```
weft designs attest --task-id <id> --structural-review-id <review_id> --reviewer-id <independent_reviewer_id> --reviewer-kind <agent|human> --verdict <APPROVED|NEEDS_REVISION>
```

Over MCP the same call is `designs action=attest task_id=<id>
structural_review_id=<review_id> reviewer_id=<independent_reviewer_id> reviewer_kind=<agent|human>
verdict=<APPROVED|NEEDS_REVISION>`.

You are the reviewer of record when you submit the attestation: never submit a verdict that
was not obtained. If you attest under your own identity you must yourself be independent of
the design's author and the task's current claimant; attesting under another alias or
switching `reviewer_kind` does not create independence, and this local mechanism cannot
authenticate reviewer aliases. Approval is immutable for its revision, so a changed design
needs a new structural check and a new attestation. With another review provider installed,
follow that provider's review instead.

Follow refusals rather than bypassing them. For delegated work, the coordinator
verifies evidence and owns completion; the implementing agent reports readiness.
For managed workflows, leave stage advancement and terminal reporting to the
worker; do not call complete around its gates.

After that task, offer the relevant next step from
`weft docs get --topic first-use-recipes`: parallel work, decision retrieval,
checking a gate, or model choice. Measure setup and first verified completion
separately when asked about time to value.

## Prefer Ad Hoc Dispatch

Run a task with foreground ad hoc dispatch by default: it runs the selected
workflow once in a provisioned checkout, needs no worker or running daemon, and
retains the result on a local branch. Choose pool placement instead when many
queued tasks are drained by long-lived workers, or for push-based remote
execution. Use a manual lane — you or another agent does the work directly and
records completion — for work no engine should run, or an operator-only step.

**Known limitation: dispatch does not confine the engine.** Weft does not
restrict which files the engine can read or write outside its run workspace.
The engine's own sandbox, if any, is the only limit on it. Choose an engine
whose sandbox fits your risk, or run it inside one. Never install binaries
from an engine run.

Enroll authority once for the checkout, then dispatch a stored task:

```sh
weft adhoc enroll --root <checkout>
weft tasks dispatch <task-id> --placement adhoc --root <checkout> --executor <engine> --model <model>
```

`--root` for enrollment must be an absolute existing directory; `--json` emits
the public enrollment snapshot and `--rotate` explicitly rotates the enrolled
issuer after its durable drain checks. Add `--workflow <name>` when the task has
no resolved workflow, and note that an executor may require `--model` (the `pi`
adapter, for example). A storage provider may require its own issuer enrollment
before dispatch; see that provider's documentation.

The result lands on a local branch `weft/lease/<id>` in the source repository.
Runs never push. Inspect the branch, run the gates, then merge or cherry-pick it
through the normal review path. When a run escalates,
`weft workspace recovery-list --root <checkout>` lists retained workspaces and
read-only recovery guidance; `weft adhoc recover-binding` audits and settles one
retained task binding. Never edit runtime authority files by hand.

### The private ad hoc store

Ad hoc dispatch always provisions a private Git store for the lease, so users no longer need a separate clone whose origin is a local mirror
refreshed before dispatch. Enrollment (`weft adhoc enroll`) is still required. The store isolates configured remote destinations under cooperative
execution; it provides no network confinement. Runs never push, and the result
still lands on a local branch `weft/lease/<id>` in the source repository. See
[ad hoc private-store behavior](https://github.com/mrothroc/weft/blob/main/docs/architecture/adhoc-private-store.md).
Hosts older than the first weft release containing the private store still need
the historical quiet-mirror setup: an enrolled clone whose origin is a local
mirror nobody else pushes to, refreshed before dispatch and never during a run.
