# ADR 0017 — A guard whose advertised reach exceeds its actual reach suppresses the mechanism that would close the gap

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Proposed; not operator-ratified
- **Date:** 2026-09-26
- **Decider:** coordinator for an internal weft task (release AW)
- **Basis:** two measurements taken during release AG, both reproduced
  independently. No new mechanism is proposed; this record exists because the
  asymmetry it describes is not stated anywhere in the repository and the
  intuitive reading of the situation is wrong in a consequential direction.
- **Related:** ADR 0002 (a prohibition with no mechanism; same limitation
  acknowledged explicitly), ADR 0016 (a verification surface must be shown
  expressible before it is built), two internal weft tasks,
  PRs #1219 and #1220

## Context

### The intuitive reading, and why it is wrong

A guard that checks less than its name suggests reads as a *weak* guard: less
coverage than one hoped for, but better than nothing, and harmless. That
reading is wrong, and the direction of the error matters.

A guard's **reach** is what it actually refuses. Its **advertised reach** is
what a reader concludes it refuses — from its name, and from the fact that it
exists at all. When the advertised reach exceeds the real one, the site reads as
covered. Nobody goes looking for a gap that appears closed.

So such a guard does not merely fail to catch its target. It removes the
motivation to build the check that would have caught it. **An absent guard
invites construction; a guard that overstates its reach does not.** The gap and
the impulse to close the gap are removed together, and only one of them is
visible.

This is why it deserves a record rather than a note. The failure is not that the
guard is weak — weakness is measurable and gets fixed. The failure is that the
guard is *silencing*, and silence looks exactly like coverage.

### The two measurements

**1. A guard whose name asserts a behaviour and whose body checks three strings.**

`TestCoordinatorTaskDiscipline_ExecutorClaimsItsOwnTask` in
`plugins/weft-sdlc/skill_content_test.go` was added to prevent a recurrence of a
specific defect: a skill document whose prose had been corrected while its
numbered checklists still ordered the opposite. Its name states a behavioural
property. Its reach is three forbidden string literals plus four required
anchors.

Measured, replicating the guard's own normalization, with all three arms in one
run:

| arm | input | forbidden fired | required missing | verdict |
|---|---|---|---|---|
| A | shipped file | 0 | 0 | ok |
| B | a reworded operative numbered step | 0 | 0 | **ok** |
| C1–C3 | each forbidden literal injected | 1 | 0 | RED |

Arm B's mutation is a numbered operative step ordering exactly the prohibited
pre-claim, worded so as not to match any of the three literals. It passes
**with all four required anchors still present** — a missing anchor would have
failed the `required` loop, so `ok` proves they survived. The mutant file
therefore states *"do not claim on a dispatched executor's behalf"* in its prose
**and** carries a numbered step ordering that pre-claim, simultaneously, green.

Arm C is what makes arm B interpretable. Without the three literals going red in
the same run, arm B's green is indistinguishable from a harness that had stopped
discriminating.

**2. The defect the guard was built to prevent, recurring in the document that
catalogued it.**

While release AG's capstone document was being written, its summary paragraph
asserted a property of the release that its own measured table contradicted. The
table had been updated; the prose summarising the table had not. That is the same
prose-right/checklist-wrong shape, in the document whose subject is that shape,
written by parties actively looking for it. Corrected in PR #1220.

The mechanism was not carelessness: the count the paragraph asserted moved after
the paragraph was written, and nothing connected the two places that held it.

## Decision

Record the asymmetry as a known failure mode of this repository's guard family:

> A guard whose advertised reach exceeds its actual reach is worse than an absent
> guard for the portion of its target it does not cover, because it suppresses
> the observation that the portion is uncovered.

Two consequences follow for how guards are named and described.

1. **A guard's name states what it refuses, not what one wishes it refused.** A
   name asserting a behavioural property, over a body that matches fixed strings,
   is a false advertisement of reach.

2. **Where a guard's reach is narrower than its name and renaming is not
   practical, the reach is stated at the guard**, together with a named example
   of something it does *not* catch. The example is the load-bearing part: a
   reader who sees "this guard is narrow" still does not know where the edge is,
   and will assume the edge is further out than it is.

An internal task (AW-5) carries this requirement for the instance that
motivated the record.

## What this record does NOT do

**There is no mechanism, and none is proposed.** Compliance is authorial
discipline. Any claim of conformance with this ADR is therefore **unverified
unless someone has measured it** — the same limitation ADR 0002 states about
itself, and stated here for the same reason: a decision record that reads as
enforced, while enforcing nothing, is itself an instance of the defect it
describes.

**A lint comparing a guard's name to its reach is explicitly rejected, not
merely unbuilt.** It would be an opt-in annotation asserting a guard's reach, and
an annotation drifts exactly like the prose it guards. A stale reach-assertion
that still passes is worse than no assertion, because it converts an authorial
claim into an apparently-mechanical one. This repository already rules that
pattern out generally; it is named here as a specific instance so that it is not
re-proposed as a fresh idea.

Under ADR 0016, any future mechanism must first be shown expressible on this
repository's real corpus, before being designed.

## The falsifiable version

The claim above is stated so that it can be tested rather than merely believed:

> For a given violation class, a class served by a guard whose advertised reach
> exceeds its actual reach will show a **lower** rate of "someone noticed this
> gap" events than a comparable class served by no guard at all.

Measuring it requires a record this repository does not keep: a series of
gap-discovery events tagged with the class involved and with whether a guard was
believed to cover it. **The prediction is currently untested**, and is recorded
here so that the instrument needed to test it is known, rather than so the claim
can be cited as a result.

## Consequences

- Guard naming acquires a review obligation that is not mechanically checkable.
  Reviewers of a new guard ask what it refuses, and whether its name claims more.
- Narrowing a guard's *name* is a legitimate and preferred outcome of discovering
  that its reach is narrow. It is not a regression, and it must not be traded for
  weakening the discrimination the guard does have.
- A guard discovered to be narrower than its name produces two separable
  outcomes: the naming fix, which is always available and cheap, and the reach
  fix, which is subject to ADR 0016 and may correctly be declined. The first is
  not contingent on the second.
- This record is prose about a property of prose. It carries no derivable value,
  by design; the counts and arm results cited above are measurements attributed
  to a date and a task, not standing properties of the tree.
