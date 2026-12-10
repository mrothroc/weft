# Spike: a guard for an agent-facing artifact asserting an enforcement fact its code contradicts

- **Status:** Decided — **do not build.** Recorded 2026-09-25.
- **Scope:** Process and verification architecture. No code accompanies this record.
- **Governing record:** [ADR 0016](../adr/0016-a-verification-surface-must-be-shown-expressible-before-it-is-built.md)
  — a verification surface must be shown expressible on the real corpus before it is built. This
  spike is an application of it, and reaches the same kind of answer.
- **Measured at:** `origin/main` @ `31329b4d`.

## The question

The unifying defect of the release this spike belongs to is *a shipped surface describes behaviour
the code does not have*. Two live instances were filed as that shape: an installed skill asserting a
retired gate, and a decision record asserting an enforcement fact the code had outgrown. Should weft
grow a guard that fires when an agent-facing artifact asserts an enforcement fact its code
contradicts?

Three directions were proposed. They turn out to have different fates, so they are answered
separately:

- **(a) discovery over enumeration** — fail when an artifact matching a prose signature is absent
  from the existing fixed guard table, converting that table's gap from silent to loud. Billed as
  the cheapest real win and the closest to the observed defect.
- **(b) cite-do-not-restate** — forbid an artifact from stating an enforcement fact at all,
  requiring a pointer to the canonical topic instead.
- **(c) behavioural pinning** — assert the documented fact against a real call, so the document
  goes red when the code moves.

## Decision

**Do not build a general artifact-vs-code enforcement-fact guard.** Not because the defect class is
imaginary — it is real and recurrent — but because the enforceable subclasses **are already built**,
and each unbuilt direction fails for a distinct, measured reason.

Searching for an existing pattern is what settled the larger half of this, in keeping with the
standing human decision `db71e471` — "always use existing patterns, don't keep reinventing them.
This is a single codebase." That decision is satisfied here by existing code rather than by a new
guard, which is a stronger form of compliance than building one would have been. Two of the three
directions ship today.

**(c) already exists for every *derivable* enforcement fact.** `.weft/doc-generators.yaml` registers
generators whose `target` is a marked region inside a served document *or a skill*, and
`verify-doc-regions` is a prerequisite of `check-impl`. The registry's `gate-binding-policy-doc`
entry generates gate binding policy values, their default, and the unresolved-name requirement
*from `core/process`* into a served document. That is precisely "an agent-facing surface asserting an
enforcement fact, derived from the code, with a check mode that fails when the code moves and the
document does not." A second mechanism for that job would be reinvention.

**(b) already exists in its enforceable half.** `tools/lint-skill-topics` fails when a bundled skill
cites a `weft docs topic=` topic absent from the live registry; it is in `check-impl`, has a
selftest, and returns 2 when it scans zero files — verified in the executable path
(`main.go:187-189`, reached via `os.Exit(run("."))`), not only in its doc comment. So *cite* is
mechanically enforced: a citation cannot dangle.

> **A first-person note, because it is the most on-point evidence this spike produced.** I was about
> to assert that vacuity guard on the strength of its **doc comment** — in the document arguing that
> prose cannot be trusted to hold a fact about code. I caught it and read the executable path
> instead; the comment turned out to be true. But the near-miss is the finding, not the correction:
> if the person reviewing *this very question* nearly sourced a code behaviour from prose, no lint
> over prose was going to prevent it. The control that worked was the habit of checking at the
> symbol, and it is a habit, not a mechanism.

What remains unbuilt in (b) is *do-not-restate*, and it is unbuildable at acceptable cost: to forbid
*stating* an enforcement fact, a checker must first decide which sentences in arbitrary prose *are*
enforcement facts. That is semantic classification, and the neighbouring measurement on this
pipeline found the analogous resolver dominated by false positives.

**(a) fails for a reason that is not about noise, and it is the interesting result of this spike.**
See the two sections below.

## Why a lexical guard is structurally wrong here — in the words of the fix itself

ADR 0001's convention is to **preserve** withdrawn text, marked superseded, so "a reader who meets
the old reasoning quoted elsewhere" can recognise it as withdrawn. The consequence is that after the
remedy landed, the retired claims are *still in the tree, on purpose*. A guard asserting "no shipped
artifact states this retired fact" therefore **fires on the fixed tree**, and its hits are correct
and intentional: the withdrawn assertions in the amendment body, the passages that quote them in
order to withdraw them, and a plugin entry point whose comment states the same fact in the **past
tense** for historical reasons — accurate, and indistinguishable from an assertion to any lexical
instrument.

Taken literally, that instance's own acceptance criterion — a sweep showing *no remaining artifact*
claims the retired fact — is unsatisfiable against the convention the same record mandates. The tree
that satisfied it still contains both phrases.

The same record documents the opposite failure in the same breath. Under the heading *"The sweep
that found this finds COPIES, not PARAPHRASES"*, Amendment 3 records that the by-name sweep **missed
a live instance**: a paraphrase in the topology companion, filed under a heading reading "Not live:",
containing neither grepped phrase. The same file already carried the correct statement twenty lines
earlier, so it contradicted itself **and the sweep reported clean across both halves**. (That
paraphrase has since been corrected, in the same change that added Amendment 3; the companion now
files the refusal under "Wired, but OFF unless an operator opts in".)

False positives on preserved text; false negatives on paraphrase; both documented in this repository
by the very fix this spike was asked to generalise. A paraphrase is precisely what survives a
retraction, because a verbatim copy is updated by search-and-replace while a restatement in someone
else's words is not. Distinguishing *asserting* from *preserving-as-withdrawn* requires reading a
`Status:` line and the surrounding amendment — authorial judgement, to which no lexical check has
access.

## Direction (a), measured: the table cannot be replaced by discovery

Direction (a) is not refuted by the section above, because it never judges whether prose is
asserting or preserving. It asks only whether an artifact matching a prose signature is *absent*
from the guard table — a weaker and more tractable claim. So it was measured rather than reasoned
about, over four signatures, against the seven artifacts the table enumerates.

| Signature | Candidates | In table | Not in table | Genuine gaps |
|---|---|---|---|---|
| primer-naming | 12 | 7 | 5 | 0 |
| subject-matter (authorship / claimant / subdelegation) | 8 | 3 | 5 | 1 |
| the rule's operative words | 7 | 4 | 3 | 0 |
| broad (`primer`) | 16 | 7 | 9 | 1 |

The false-positive population is stable across signatures and is a property of the repository's
conventions, not of the signature: **staged copies** of table members (byte-identical to their
sources, verified by hashing both sides, and already guarded against drift by
`verify-bundled-package`), **decision records** (self-defeating to enrol, per the section above), and
**incidental mentions** in documents about unrelated subjects.

The one candidate that is not noise is the topology companion,
[`design-authorship-continuity.md`](design-authorship-continuity.md) — notable because it is the
exact file that carried the real missed paraphrase. So discovery would have surfaced the file that
mattered. That looks like a win for (a), and it is the reason this spike did not stop at the
false-positive count.

**It is not a win, and the reason is the finding.** Tested against the guard's actual predicate, that
file **fails** it — and so do the other non-staged candidates, while two known table members pass,
so the probe discriminates:

```
FAIL  docs/architecture/design-authorship-continuity.md   (9197B)
FAIL  docs/architecture/e2e-capstones.md                  (17253B)
FAIL  docs/adr/0001-design-primer-authorship-continuity.md (32013B)
PASS  sdlc-contract/docs/agent-supervision.md             (23501B)   <- positive control
PASS  sdlc-contract/docs/design-documents.md              (8060B)    <- positive control
```

The companion fails not because it is stale but because it is a **topology description**: it maps
which mechanism is wired where. It does not instruct an agent to act, so it does not carry — and
should not carry — the operative subdelegation paragraph the predicate looks for. Enrolling it would
turn the test red, and the only way to green it would be to **edit the document's prose to satisfy
the guard**.

That is the decisive objection, and it is a stronger one than noise:

> **Table membership is a judgement about an artifact's ROLE — does it instruct an agent to act? —
> not a property of its TEXT. No prose signature can recover role.** A discovery rule promoted to a
> gate would therefore dictate documentation content rather than check it, forcing operative
> language into descriptive documents so that a relation the checker invented becomes true.

ADR 0016 names that failure at pipeline scale: a surface encoding an authoring convention is not
generic, and weft is generic by construction. Direction (a) reproduces it exactly, at small scale.

A secondary objection is sufficient on its own: a discovery rule needs an exclusion list to suppress
staged duplicates, decision records and incidental mentions — and **an exclusion list is an
enumeration**. Direction (a) does not escape the fixed-table gap; it relocates it one level down,
into a list that drifts the same way for the same reasons.

## The fixed artifact table (gap 2): explicitly accepted, with reasoning

Accepted rather than addressed, and not merely because the measurement found no maintainable gap.
Accepted because **enumeration is the correct mechanism for this predicate.** Membership encodes a
human judgement about an artifact's role that no signature reconstructs; a fixed list of seven
artifacts, each deliberately chosen, is an honest representation of that judgement. A discovery rule
would convert a silent gap into a loud false alarm, and a guard that cries wolf trains readers to
ignore it — strictly worse than the enumeration it replaced.

What keeps the table honest is not a meta-guard: its members are the *sources*; the four staged
copies are byte-compared by `verify-bundled-package`; and a genuinely new operative artifact arrives
through review, which is the control that has actually caught these defects.

## Would either proposal have caught the two live instances?

This is the decisive test: a guard that would have caught neither is not worth building.

| | Stale **installed** skill | Decision record asserting a retired enforcement fact |
|---|---|---|
| **(a) discovery** | **No.** The artifact lived *outside the repository* while the repo copy was correct. A discovery rule scans tracked files. | **No.** It would flag the decision record, which is self-defeating to enrol; and the record fails the predicate anyway. |
| **(b) cite-not-restate** | **No detect** — but it would have **reduced the harm**: a pointer resolves at read time against the current binary, so a stale copy carries no frozen claim. | **No.** A decision record's purpose *is* to state the decision. "Never state an enforcement fact" is incoherent for that genre. |
| **(c) behavioural pinning** | **No.** It cannot reach a file outside the repository from CI. The instrument that actually fixed it was a source-vs-installed **hash detector** (`weft install --check-assets`, exit 0/1/2/3) — a different shape entirely. | **Detect yes, remedy no.** "Zero non-test callers" is a checkable claim and would have gone red when the caller landed. But the remedy — an amendment correcting the record *while preserving* the withdrawn text — is inherently authorial. |

So (a) and (b)'s unbuilt half catch **neither** instance. (c) catches **one of two, detect-only**, at
the highest cost of the three, and its derivable-fact subclass already ships as generated regions.
The detect/remedy distinction is kept separate rather than blurred: a guard could have rung the bell
on the stale record; nothing mechanical could have written the correction the record needed.

**One asymmetry deserves its own line.** Half the observed instances lived **outside the tree any
repo guard can inspect** — in an operator's installed client directory. No guard in `check-impl`
could have reached it, whatever its design, and the instrument that did reach it is a
source-vs-installed hash comparison rather than a doc-vs-code check. A remedy class that cannot
address half of its own observed population is not a general remedy.

## The uncomfortable evidence, recorded in both directions

The burndown that produced this spike generated **five** instances of a surface asserting something
false **in the wave's own dispatch instructions** — a staging premise, a retired binary claim, a
wrong test-normalisation claim, an instruction to cite repository names that a shipped guard forbids
(that one went red in CI), and a premise that would have converted accurate prose into an enforceable
false declaration had an agent obeyed it literally. The last is the sharpest: it was refuted by the
very measurement its own acceptance criteria demanded.

**Three of those five were caught by an agent reading the source. None was caught by a mechanism.**

That cuts both ways and is recorded as such. It is the strongest available evidence that the defect
class is real and recurrent — an argument *for* a guard. It is also the strongest evidence that the
effective control is a standing instruction to the reader ("if a premise you were given is wrong,
say so") rather than a check: that instruction is cheap, fully general across every surface
including prose no lint will parse, and had a three-of-five hit rate in one wave, against the
zero maintainable gaps this spike measured for the guard.

It also names the real residual exposure, which is not the surface this spike was filed about:
**dispatch prose — briefs and task descriptions — is the one agent-facing surface guarded by
nothing**, and it is the surface that directs the work. The honest remedy is the standing instruction
and the reviewer's obligation to verify premises at source, not a lint over skill text. Recording
that is the useful output of this spike, even though it is not a thing to build.

## What would change this decision

This is a judgement on the corpus as measured, not a permanent prohibition. Revisit if any of:

1. **An enforcement fact becomes derivable but is still hand-copied.** It belongs in a generated
   region — the existing mechanism, not a new one. This is the common case and needs no decision.
2. **A third or fourth live instance appears whose remedy a detector could have produced**, not
   merely flagged. Two instances, one of them detect-only and one unreachable, is below any
   reasonable bar; a pattern of detect-and-remedy instances would change the arithmetic.
3. **Table membership becomes derivable from something other than prose** — an explicit machine-
   readable marker an author opts into per artifact. Note the known trap: an opt-in annotation
   drifts exactly like the prose it guards, and a stale annotation that still passes is worse than
   none.
4. **Dispatch prose becomes a durable, addressable artifact.** This is a condition, **not a
   recommendation, and deliberately not a proposal.** Today dispatch prose is ephemeral messaging,
   so there is no artifact to check and nothing to build against; the honest statement of the
   residual exposure is that it sits on a surface that does not yet exist as an artifact. Were it
   ever stored, the question worth asking first is whether its claims could be checked against the
   guards already in `check-impl` — the instruction that went red in CI would have been refused
   before dispatch rather than after. Answering that is a pipeline change, and ADR 0016 requires
   scoping it as one rather than smuggling it in as a lint.

## Limits of this conclusion

The corpus measurement used four prose signatures over tracked Markdown at one revision; a fifth
would return a different candidate set, though the false-positive *population* is a property of the
repository's conventions rather than of the signature, which is why the result is stable across the
four. The predicate probe reimplements the guard's matching logic rather than invoking the guard, so
it is faithful to the predicate as read, and it carries two positive controls for exactly that
reason. The acceptance-test verdicts are reasoned from what each proposal could mechanically observe,
not from running an unbuilt guard against history — the correct method for a spike whose conclusion
is not to build, but a judgement, and recorded as one.

No code was written, so there is nothing to mutation-prove. A proof is not manufactured here to
satisfy a form.
