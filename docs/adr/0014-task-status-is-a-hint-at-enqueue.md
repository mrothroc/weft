# ADR 0014 — Task status is a hint at enqueue, not a process-state contract

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

Status: Accepted (2026-09-22); operator-ratified 2026-09-22, for an internal task. Amended in place by ADR 0015 (2026-09-23): the
deferred host-inference ownership below is replaced; the worker fail-closed
line stands.

## Context and ownership

The dispatch path that carries a task's real status into a workflow had a
category error baked into it. Task status and process state are two different
namespaces. Task statuses are SDLC vocabulary owned by the storage plugin:
`todo`, `claimed`, `needs_design`, and their kin are lifecycle values the store
defines and writes. Process states are arbitrary and owned by the workflow file.
A process author names them whatever their flow requires.

The two namespaces coincide only for `software-engineering`, whose states were
deliberately named after SDLC statuses. That coincidence is what made "start the
workflow at the task's status" look universally sensible. It is not. A custom
workflow declares its own states, and the e2e `availability` process declares
only `working` and `checked` (`test/e2e/ae_capstone_test.go:327-337`).

The defect that prompted this record was narrower: dispatch discarded the task's
real status and restarted the process at its initial state, so a `needs_design`
task fell through to an implementation stage. The first repair made the status
select the start state and refused when it named no state in the resolved
process. That refusal is a hard error in the enqueue path. Implemented literally,
it forbids dispatching any task to any custom workflow whose states are not SDLC
status names, because a task's status can never name a state in a foreign
vocabulary. The end-to-end suite caught exactly that refusal — both the release
capstones and the gate-behaviour e2e tests — because those are the only tests
that dispatch a real task against a custom process with an independently
authored state set.

## Decision

### The enqueue layer treats task status as a hint

Where the enqueue path resolves a workflow spec, the task status is advisory. If
it names a state in the resolved process definition, the workflow starts there.
If it names no such state, the workflow starts at the process initial state and
no error is returned. The status was never meaningful in that namespace, so
falling back is not the silent discard this work set out to prevent — it is the
correct reading of an inapplicable hint. An empty status continues to mean the
process initial, and the value is still trimmed.

### The worker layer stays fail-closed

`core/worker/workflow.go` continues to refuse when a supplied `StartState` is
unknown, on both the start and target cursors. The two layers differ because
what each receives differs in kind. At enqueue the value is an inferred hint the
host derived from a task's status, and it may simply belong to another
vocabulary. On the worker's lease the value was explicitly supplied, so an
unknown `StartState` is a genuine defect in whoever built the lease rather than
an inapplicable label. There the refusal is meaningful and is retained
unchanged.

### Accepted cost

A task carrying a mistyped SDLC status now falls back to the process initial at
enqueue instead of being refused there. This is intended. The fail-closed
property is preserved at the worker, where an explicit bad start state is still
refused; the enqueue layer is not the place to detect that. No typo detection is
attempted, deliberately, because distinguishing a typo from a foreign vocabulary
would require the host to know every process's states as SDLC words, which is
the category error this record retires.

### The rejected alternative

The alternative considered was to implement the strict refusal end to end and
change the e2e fixtures so every custom process's tasks carry a status inside
that process's own vocabulary. It was rejected. It would make the published
custom-workflow contract depend on task status and process states sharing a
vocabulary, a property nothing documents or enforces. Because the requirement
would be invisible, it would break real users' custom workflows in exactly the
way it broke the capstones. Requiring a workflow author to name their states
after SDLC task statuses inverts who owns which namespace.

### The deferred proper fix

The long-term correct design gives the storage plugin ownership of the mapping
from a task's status to a process start state, instead of the host inferring it.
The plugin is where the status vocabulary lives, so it is the only layer that
can translate a status into a start state without assuming the two namespaces
coincide. That is a host-to-plugin protocol change and is out of scope here. It
is recorded as an internal task in an internal release
(amended in place by ADR 0015; the release id previously cited here,
an internal release, was stale).

### Why the unit tests could not have found this

The unit tests resolve workflows against fixtures, and those fixtures declare
states whose vocabularies match the statuses the tests feed them by construction.
A fixture built to demonstrate the mapping will always agree with the mapping, so
the suite cannot observe a mismatch the fixture was written to avoid. It is the
end-to-end suite that can: both the release capstones and the gate-behaviour e2e
tests, which dispatch a real task against a real custom process with an
independently authored state set. What distinguishes those tests is not that they
are capstones but that their process is authored independently of the mapping,
which is exactly the condition the unit fixtures exclude. A green package suite
in this repository is therefore not evidence that the dispatch contract holds for
custom workflows.

## What this does not establish

- That a task status and a process state are ever the same value in general;
  they coincide for `software-engineering` only because its states were named
  after statuses.
- A plugin-owned status-to-start-state mapping; that is deferred to an internal task and is not implemented here.
- That the worker's fail-closed refusal applies to inferred statuses; it applies
  only to an explicitly supplied lease start state.
- Any typo detection, status validation, or warning for a status that names no
  process state.
- Any change to the e2e fixtures or to the published custom-workflow contract.
