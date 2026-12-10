# ADR 0016 — A verification surface must be shown expressible on the real corpus before it is built

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Accepted (2026-09-25); operator-ratified
- **Release:** an internal release ("Checks That Don't Check — AM: the task-level invariant surface") — **CANCELLED** on its own kill criterion
- **Measurement:** an internal task (the AM kill gate)
- **Scope:** Process and architecture. Constrains future proposals; no code change accompanies this record.

## Context

AM proposed a new verification *representation*: a per-task map from each acceptance criterion to the
files and tests satisfying it, a `TaskInvariantSnapshot` aggregating task, approved design and a
resolved commit range, and two deterministic three-valued predicates over it.

The justification was a measured coverage differential on this pipeline — `review_design` reaches
88–95% across the target defect classes while `review_code` sits at 25–28% — combined with the claim
that coverage is a property of the representation a gate sees rather than of the gate's quality. The
remedy taken from that claim was: introduce a new representation, not another gate over the same one.

The release was structured well. It carried a kill criterion with a real cancel outcome, thresholds
fixed before anything was built, and a backfill protocol with blinding. It passed nine plan-review
rounds.

Its own kill gate returned **NO-GO on both predicates**, and the operator cancelled the release and
abandoned the branch. Nothing from AM reached `main`.

## Decision

**Before a verification surface is designed, measure whether the corpus it must judge can express
what the surface would check. That measurement precedes the plan, not the implementation.**

Two further constraints follow from why AM failed.

**A new representation is a pipeline redesign, and is scoped as one.** AM's single representation
required a new task entity field, a SQLite migration passing through a destructive table-rebuild path,
the interchange export/import boundary, the host CLI flag codec, a gate-catalog entry plus
plugin-server registration plus manifest regeneration, a hand-maintained constant in an e2e capstone,
and a gate that would have bound at `in_progress → verified` for every task. Framing that as a
"falsifiable pilot" was the right instinct *for* a redesign; it did not reduce the scope, it disguised
it. A proposal that adds a representation states its full blast radius up front.

**A surface that encodes an authoring convention is not generic, and weft is generic by construction.**
Core owns no domain; SDLC vocabulary lives in one plugin. AM's key contract required acceptance
criteria to be a top-level numbered list with consecutive ordinals. **39% of this repository's own
historical acceptance criteria did not parse under it**, and the proposed remedy — authored stable
labels — was a format migration across every stored task. A tool that routes for arbitrary projects
cannot require its users to rewrite prose so that a relation the tool invented becomes checkable.

## The measurement that decided it

Over 38 completed tasks drawn from three shipped releases, with thresholds fixed beforehand and
nothing altered after a number was seen (proven by an empty diff of the five dependent packages):

- `ac_evidence_declared`: 10 FAIL / 5 PASS over its 15 judgeable tasks — but **19 of 21 diagnostics
  were false positives**. Every corpus task was completed and merged, so each had already passed the
  existing gates.
- Adjudicated against a rule fixed before it was applied — *artifact-bearing* (satisfaction is a repo
  state at a commit) versus *process-bearing* (satisfaction is an act recorded outside the repo) — the
  diagnostics were **0 artifact-bearing, 18 process-bearing, 1 record-bearing, 2 ambiguous**.
- Qualifying FAILs: **0 strict, 2 generous, against a bar of 3.** Both bounds below it, so the verdict
  did not rest on the adjudicator's judgement.
- `design_alignment_declared`: 2 FAIL / 4 PASS / 17 CANNOT_EVALUATE over 23 tasks, with two of its
  three arms never judging anything.

**29% of the corpus's enumerated acceptance criteria (21 of 73) are not expressible in the
representation at all.** They are satisfied by acts: *break the guard, watch it fail, restore*;
*`make check` green with the exit status captured unpiped*; *re-run both reviews to APPROVED and record
the dispositions*. No file in any diff can satisfy those.

Neither predicate was defective. Each did exactly what it documented. **The representation did not fit
the corpus it was built to judge.**

## The inversion, which is the part worth carrying

If coverage follows the representation, then the high-coverage representation was **already in the
pipeline**. `review_design` reaches 88–95% precisely *because it reads prose*, and prose is the only
representation here that can carry a process-bearing obligation. AM attempted to convert
prose-expressible obligations into artifact links, and roughly a third do not survive the conversion.

The coverage gap was on the code-review side, and the remedy chosen was a new artifact relation rather
than widening what code review sees — the same category error one level down.

⇒ **When a proposal cites a coverage differential, first ask what the high-coverage surface is doing
that the low-coverage one is not.** Building a third thing is the expensive answer and should come last.

## Consequences

- Any surface requiring existing prose to be re-authored to become machine-checkable will hit this
  wall. Expressibility is measured on the real corpus first; it is a short probe.
- The reserved `Task Alignment` dimension **stays reserved and stays excluded** from the design-score
  denominator. That is the correct end state, not a regression.
- AM's branches remain on origin as the record; the measurement, protocol and corpus enumeration live
  in the release description and the task's status history, which outlive the branch.
- Five defects found incidentally during AM are independent of the surface and remain open on their
  own merits.

## What this record does not say

It does not say the representation cannot work, and it does not say the underlying claim about
representations is wrong. The supportable claim is narrower: **the surface did not earn its place on
the evidence available.** A future proposal that first demonstrates its corpus can express what it
intends to check is not foreclosed by this record.

It also does not fault the pilot's structure. The kill criterion, the pre-registered thresholds and the
blinded backfill are why a negative result was obtainable at all — including the lane running the
scrutiny protocol against its own good news, adjudicating a 10-FAIL result that would have let the
release ship down to 0 qualifying FAILs. **A pilot that cannot fail has already failed.** This one
could, and did, and the cost was bounded because it was built to be.
