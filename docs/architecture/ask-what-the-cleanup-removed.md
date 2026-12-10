# Ask what a cleanup REMOVED, not what it changed

Release AG retired a suppression inventory: every parameter a shipped schema
advertised while no handler read it was either wired up or withdrawn, until
`paramcontract.Baseline` held nothing. Every task in it passed its own
acceptance criteria, `make check`, and `weft code review`.

Twice during that work, succeeding broke something, and no gate in this repo
noticed. Both times the same question found it, and it was asked by a person
reading a diff, not by a check.

This document records the question, why the existing guards cannot ask it, and
the deliberate decision not to build one that tries.

## The question

> A diff shows what moved. It does not show what STOPPED BEING TRUE.

When a change removes something, ask separately:

- what it removed **on purpose** — the thing named in the task; and
- what it removed **as a side effect** — a property that existed only because
  the removed thing existed.

The second is invisible to a diff review, because the diff shows the deletion
you intended and says nothing about the invariant that was riding on it.

## The instances

**A guard that rode on the list it was meant to outlive.**
`paramcontract.Suppress` returns its input unchanged when a tool has no
suppression entries. The per-branch `additionalProperties` strictness in the
derived schemas was materialized *below* that early return. So the strictness
was never a property of the schema; it was a by-product of the tool having
something suppressed. Emptying the inventory for a tool took the strictness
with it, silently, and nothing failed — a schema that stops constraining
produces no error, only a wider accept.

One slice did not lose it, and the difference is instructive: that task
authored the per-branch shape in the full source schema instead of letting the
generator supply it. The property then belonged to the artifact rather than
to the generator's side effect, and survived the cleanup that removed its
former cause.

**A test whose subject was removed while the test kept passing.**
One arm of the parameter CLI test existed to prove that the parameter contract
refuses an unconsumed flag. Retiring the last unconsumed parameter on that tool
meant the command-line parser rejected the flag first, so the arm no longer
reached the refusal it was written to exercise. It kept passing — for a reason
that was no longer the reason it was written for. A test that passes for the
wrong reason is indistinguishable, from the outside, from one that passes for
the right one.

**The same shape one level up: a document whose prose was corrected and whose
checklist was not.** A later task in the same release fixed the narrative claim
in the agent-facing documents it touched and left their operative numbered
steps stating the opposite; one of those files had no content guard at all. The
framing that task recorded is worth keeping: *a document whose prose is right and whose
checklist is wrong is worse than one uniformly wrong*, because the prose buys
the reader's trust and the checklist is what they execute.

## Why no existing guard reaches these

The parameter contract walks **advertised → consumed**. That is its whole
scope, and it is narrower than its name suggests to a reader. It has no opinion
about:

- schema *strictness* (whether unknown keys are rejected),
- schema *shape*,
- runtime → advertised direction (values a handler accepts that the schema
  omits),
- parameter *types*, or
- whether a test still exercises the path its name claims.

`make check` cannot reach them either, for a structural reason: every instance
above is an *absence*. One removed a constraint, and an absent constraint
rejects nothing rather than failing. One removed a test's reach while leaving
the test green. One removed the agreement between a document's prose and its
checklist, and no suite reads either. None produces a signal, and a suite can
only observe signals.

`weft code review` is blind to them for a different reason, and it is worth
naming because the review here is agentic rather than diff-only: it can read
the files it is given. What it is not given is the version of the tree in which
the deleted property still held. Asked whether a change is correct, it reads
the change; nothing in the diff says that a constraint used to be materialized
by the code being deleted, or that a test arm used to reach further than it now
does. The reviewer would have to know what to ask, which is the whole content
of this document.

## Decision: do not build a guard for this

**Decided deliberately, not by default.** The reasoning, and what would change
it:

The question is not expressible as a check. ADR 0016 requires measuring whether
the corpus can express what a new verification surface would check *before*
designing it, and the thing being checked here is a counterfactual: *would this
property still hold if the change had not happened?* A guard can assert that a
property holds now. It cannot enumerate the properties that used to hold for
reasons that have since been deleted, because nothing in the tree records that
a property had a cause.

The two concrete instances *are* individually guardable after the fact — one
could pin the strictness per tool, or pin the refusal the test arm exercises —
but those guards protect the two sites already found. They do not ask the
question, and pinning each site as it is discovered is a strictly worse
instrument than a reviewer who asks it once.

A prose-level check over task descriptions and briefs is specifically ruled
out. An AG task measured the false-positive rate of identifier-shaped scanning
over this repo's own comment corpus and found the unresolved population almost
entirely benign, including ordinary English words. ADR 0002 records that some
conventions in this repo are believed unmechanisable and that compliance with
them is authorial discipline; this is one of them.

**What would change the decision:** further instances whose *shape* is the
same while their *surface* is not — that is what generalization looks like, and
it is not a contradiction: the reversal condition needs surfaces a single
narrow guard could not have been written for, sharing a signature a check could
name. The instances above do not meet it. Each was found by a different
question about a different artifact (a generated schema, a test fixture, a
prose document), and the only thing they share is the reviewer's question. A
question is not a signature. Concretely: the decision reverses when someone can
state, in one sentence, a property a check could evaluate that would have
flagged every instance recorded here — and can show it evaluating that property
on this repo's corpus without a false-positive rate that buries the signal, as
ADR 0016 requires. Until then the question belongs in review, not in CI.

## The reversal condition, measured

This section records a measurement of the reversal condition stated above, run
on 2026-09-26 against this repository's real history. **The condition is not
met.** This confirms the standing decision; it does not reverse it, and nothing
here is a proposal for a guard. ADR 0016 required the corpus be shown able to
express the property before any surface was designed, so the condition was
measured rather than reasoned about.

The predicate tested, in one sentence: **a constraint or assertion present at
the baseline commit is absent at the child commit.**

**Arm A — the V01 surface, generated schemas.** Over all 44 commits touching
`plugins/weft-local/schemas/`, the predicate was the count of the string
`"additionalProperties": false` decreasing from parent to child. It fired 3
times in 44: `ccdcd339` (releases, 14 to 0), `cc3decdf` (decisions, 4 to 0) and
`a14d9fd1` (knowledge, 6 to 0). Sensitivity to V01 was 3/3 — the instrument is
not broken. But all three firings are intentional retirements whose disposition
would read "yes, intended", because the removed occurrences were never the
parameters any commit named: they were the generator side effect that rode on
them, and the retirement took the side effect with the cause. The magnitude
carries no information either: retiring three parameters removed 14
constraints, while retiring eighteen produced a net **increase** of one
(`475a3403`, the slice that authored the per-branch shape in the full source
schema and kept it). A guard fed this predicate would fire on intentional
cleanup and be dispositioned "intended" every time.

**Arm B — the V02 surface, generalized to test assertions.** Over the 100 most
recent commits touching `*_test.go`, the predicate was at least one removed
line matching an assertion vocabulary. 39 of 100 fired, across 230 removed
assertion lines. All ten highest-count firings are legitimate — whole-file
deletions of code that was itself removed, or assertions that moved to a new
file in the same commit, with 8 of the 10 adding more assertion lines than they
removed. The predicate observes the ordinary shape of a test refactor. A guard
at this rate demands a written disposition on about two commits in five, and the
answer is always "intended".

**Arm C — the decisive measurement.** Sensitivity to V02 is **0/1**. The commit
that retired the last unconsumed code parameter, `475a3403`, touches
`plugins/weft-local/parameter_cli_test.go` with 17 insertions and 0 deletions;
the removed-assertion count is 0, so the predicate never fires. That commit
noticed and compensated: it re-declared the retired root parameter inside the
fixture, with a comment stating that the refusal it asserts is only reachable
when the flag is declared. Had it not noticed, the file would have been
untouched entirely — zero lines — and the arm would have stayed green while the
command-line parser rejected the flag before the refusal path ran. The property
lost is that an argument still reached a refusal; nothing the predicate examines
changed, so the firing is silent in exactly the way the class describes.

The schema surface cannot stand in for V02. `475a3403` does change the schema,
but on that surface it is indistinguishable from the three intentional
retirements — same subject shape, same mechanism, same "intended" disposition.
A firing there is a coincidence of surfaces, not observation of the class.

One objection is worth disposing of. `HEAD` and the merge-base are different
baselines and answer differently in general, and for merged history this
repository's squash-merge model makes the commit the pull request. Neither
choice rescues the predicate, because the V02 commit removes nothing from that
file under any baseline; its diff is empty in the file the property lived in.

This is the [ADR 0017](../adr/0017-a-guards-advertised-reach-suppresses-the-fix-for-its-gaps.md)
shape. A guard fed a prior-state diff can report that a removal was
acknowledged; it cannot report that the invariant the removed entry carried
still holds. A guard named for invariant preservation, fed this predicate, would
advertise a reach it does not have, the site would read as covered, and the
disposition would become a rubber stamp.

**Residual, stated plainly:** V01 and V02 remain unobserved after this
measurement. Nothing was built, so no removal class became observable, and this
measurement closes nothing. It removes one candidate route.

## The control that did work

Measured at this release's close: ten assertions in its dispatch instructions
and acceptance criteria had by then been shown false. Seven were caught by an
agent or the capstone head reading the source and saying so. Two were caught by
the coordinator reviewing its own earlier output. One was caught by a mechanism,
and only indirectly: CI went red on a lint violation produced by obeying the
instruction, never on the instruction itself.

That framing is load-bearing, so read it precisely. It is a count of what had
been found by that date — not a claim that the release contained no more. Anyone
re-reading this record later may find an eleventh, and the sentence above
survives that, because it reports a measurement rather than a property of the
release. The claim it replaced did not survive: "every one of this release's
false premises was caught by an agent" was a universal quantifier over a
population that was still growing, and it became false when another row arrived
hours after it was written.

That is the distinction worth keeping, because it is not "avoid numbers in
prose." A number attached to a measurement and a date is durable. The same
number asserted as a permanent property of the subject is the same defect as
"every one", wearing a numeral instead of a quantifier.

The tally is stated here because getting it wrong is this document's subject.
Three hand-maintained counts of it disagreed simultaneously — the acceptance
criteria said four, the release description said five, the dispatch brief said
six — and the population measured ten. A hand-maintained count of *times a
hand-maintained fact was wrong* was itself wrong in three places at once, which
is this release's thesis reproducing inside its own capstone. No guard would
have caught that: it is prose about prose, and the only instrument that reached
it was counting the population instead of adopting any of the three figures
offered.

There is also a harder reason no generator could have held this fact, and it is
the one that settles the question. The tally's source was never in the corpus.
This repository records no machine-readable ledger of premise refutations — the
population lived in a conversation. So a generator had nothing to read and a
`--check` mode had nothing to compare: **you cannot generate a fact whose source
is not in the tree.** That is ADR 0016's expressibility test failing at the
first step rather than at the design step, and closing it would mean first
inventing the ledger — a new representation, and therefore a pipeline redesign,
scoped as one. This instance is evidence for the decision recorded here, not
against it.

The clause responsible is the standing instruction to report a premise that
turns out to be wrong rather than working around it. It is authorial
discipline with a human in the loop. On this release it outperformed every
guard that did not exist, which is the only fair comparison available.

That clause is also the one thing here that generalizes: the artifacts are
guarded, and the instructions that direct work on them are not. Recording that
asymmetry is the remedy. Guarding the instructions is not.
