# ADR 0002 — Sanctioned exceptions must be discoverable at the prohibition

> Publication note (2026-11): product names and internal work-item identifiers are redacted; the record is otherwise unchanged. Originals: the archived repository.

- **Status:** Accepted; operator-ratified 2026-09-21
- **Date:** 2026-09-01
- **Decider:** implementing agent for an internal weft task
- **Basis:** the measured evidence resolved the task's conditional escalation
  without a remaining fork; design review session
  `7d04dff4-8314-45a4-bfe6-2f2103664d49` approved the design. Per the
  repository's decision-recording rule, this agent decision is recorded in an
  ADR rather than the human/oracle-only KB.
- **Builds on:** ADR 0001, especially its audited authorship-handoff waiver
- **Related:** an internal weft task; `6f3b7a24` (#1076); KB
  `7bf0fb27-8647-4209-87a3-3def64785304`,
  `db71e471-5ac8-4e82-b1f6-05bb207569e6`

## Context

### The failure this exists to prevent

A prohibition can be accurate and still be operationally incomplete. If it has
a sanctioned exception but does not reveal that fact, a reader who genuinely
needs the exception has no reason to search for its procedure. The likely
outcomes are an unnecessary stop or a quiet violation of the prohibition.

ADR 0001 supplies the concrete case. Design authorship continuity prohibits a
different context from implementing a design it did not author and review. It
also provides one sanctioned exception: when the original author cannot
continue, the replacement claimant records an audited handoff with
`design_cleared_by` and `design_cleared_reason`.

The exception first reached only `plugins/weft-local/skills/sdlc.md`. Commit
`6f3b7a24` (#1076) corrected the coordinator-facing
`agent-dispatch-burndown` skill by placing the audited handoff beside the
prohibition. The incident showed that a canonical procedure is insufficient
when the point-of-action artifact never tells the reader that procedure exists.

### Measured skill evidence

The 16 upstream skill sources were measured, rather than their generated cloud
copies. “Prohibition” means the skill directs the reader to preserve design
authorship continuity; “exception” means the same skill makes the audited
handoff discoverable.

| Source skill | Prohibition | Exception |
|---|---:|---:|
| `plugins/weft-sdlc/skills/agent-dispatch-burndown.md` | yes | yes |
| `plugins/weft-local/skills/sdlc.md` | yes | yes |
| `plugins/weft-sdlc/skills/anti-patterns.md` | no | no |
| `plugins/weft-sdlc/skills/brainstorming.md` | no | no |
| `plugins/weft-sdlc/skills/code-review-burndown.md` | no | no |
| `plugins/weft-sdlc/skills/coordinator-task-discipline.md` | no | no |
| `plugins/weft-sdlc/skills/deploy-ceremony.md` | no | no |
| `plugins/weft-sdlc/skills/deploy-verification.md` | no | no |
| `plugins/weft-sdlc/skills/objective-verification.md` | no | no |
| `plugins/weft-sdlc/skills/plan-breakdown.md` | no | no |
| `plugins/weft-sdlc/skills/plan-review-burndown.md` | no | no |
| `plugins/weft-sdlc/skills/plan-structure.md` | no | no |
| `plugins/weft-sdlc/skills/systematic-debugging.md` | no | no |
| `plugins/weft-sdlc/skills/tdd-cycle.md` | no | no |
| `plugins/weft-sdlc/skills/test-verification-burndown.md` | no | no |
| `plugins/weft-sdlc/skills/walking-skeleton-vs-spike.md` | no | no |

The correlation is exact: both skills that state the prohibition disclose the
exception, and the other 14 do neither. This means the skill-placement question
is already settled. The two compliant skills stay as they are; adding waiver
text to unrelated skills would create duplication without improving discovery.

### Measured documentation evidence

The same measurement over the documentation layer found five artifacts that
state the prohibition without making its sanctioned exception discoverable:

| Source document | Prohibition | Exception |
|---|---:|---:|
| `sdlc-contract/docs/design-documents.md` | yes | no |
| `sdlc-contract/docs/agent-supervision.md` | yes | no |
| `sdlc-contract/docs/agent-onboarding.md` | yes | no |
| `internal/mcp/docs/agent-workflow-gates.md` | yes | no |
| `docs/architecture/verification-pipeline.md` | yes | no |

This refutes a skill-only framing. The defect follows the prohibition into any
artifact a reader may act from. Four of these documents had just strengthened
the prohibition, and `agent-onboarding` states it independently at both the
design and implementation steps. Leaving them silent would reproduce the
failure one documentation layer above the skills.

## Decision

The repository-wide rule is:

> **Any artifact that states an actionable prohibition with a sanctioned exception MUST, at the point of prohibition, either state the exception or explicitly say that the exception exists, identify when it applies, and give an exact route to the canonical instructions; silence or a generic “see also” is noncompliant.**

The terms are defined as follows:

- **Actionable prohibition:** a direction that tells the artifact's reader not
  to take an action in the workflow they are performing. Historical discussion,
  a description of another component's policy, or a domain mention is not an
  actionable prohibition.
- **At the point of prohibition:** in the same operational section or list item,
  or in an immediately adjacent paragraph. Merely mentioning the exception
  elsewhere in a long artifact does not make it discoverable when the reader
  encounters the prohibition.
- **An exact route:** an unambiguous stable topic, a file path plus section, or a
  command that reaches the authoritative procedure. “See also,” “consult the
  docs,” or another generic cross-reference is not exact.

Deferral is allowed. A deferring artifact does not need to copy parameters or
enforcement detail, but it must carry all three discovery facts: the exception
exists, the condition that makes it applicable, and the exact canonical route.

For design authorship, `weft docs get --topic agent-workflow-gates` is the canonical
documentation procedure. The two skills retain their existing inline waiver
instructions because each is a point-of-action surface that already complies.

### Why this is an ADR

The rule governs multiple artifact types and needs durable rationale,
definitions, and rejected alternatives. A load-bearing source comment would be
invisible to Markdown authors, and the repository has no existing authoring
guide that naturally owns both skills and documentation. The repository's ADR
directory is already part of agent orientation, so it is the discoverable,
reviewable home for this cross-artifact decision. The KB remains reserved for
human/oracle decisions; this implementation record belongs in the repository.

## Consequences

**Enabled.** A reader who encounters a prohibition can distinguish “never” from
“not normally, but this named exceptional condition has an audited route.” The
procedure can remain canonical without making its existence invisible.

**Bounded duplication.** Deferring artifacts repeat only the exception's
existence, trigger, and locator. The operational parameters remain canonical,
which limits future drift.

**Artifact-general scope.** The rule applies to skills, process documentation,
onboarding, and architecture guidance when they direct reader action. It does
not require an audit or policy catalog in every artifact that merely discusses
the domain.

**No enforcement inference.** Discovering a sanctioned exception says nothing
about whether a running deployment refuses violations. Documentation must keep
the binding operator discipline, the audited exception, and optional runtime
enforcement distinct.

**⛔ THIS RULE ITSELF HAS NO MECHANISM, AND THAT IS A PROPERTY OF THE RULE, NOT
AN OMISSION.** Nothing lints it. Compliance is authorial discipline, so it fails
open on exactly the author who does not think of it — the same shape as the
failure it exists to prevent, one level up. Recorded here at operator
ratification (2026-09-21) rather than left implied, because ratifying it in
silence would imply a guarantee it cannot give.

Mechanising it is believed to be infeasible rather than merely unimplemented.
Detecting "states a prohibition but not its exception" in prose is the same
class as extracting checkable claims from documentation, which the doc-currency
rule rejects on measured precision grounds: real artifacts legitimately discuss
prohibitions belonging to other components, describe superseded policy, and
name the domain without directing reader action. A checker that cannot separate
those would either flood authors with false positives or, worse, go green on a
real omission. A stale assertion that still passes is worse than no assertion.

What follows: treat a compliance claim about this rule as unverified unless
someone measured it. The audit in this ADR was hand-measured over 16 skills and
the documentation layer on 2026-09-01; it is evidence about that date, not a
standing guarantee.

## Generated-artifact consequence

Generated copies are never edited as the source of this decision. A change to a
skill lands in the weft OSS source first and then requires a separately owned
cloud-worker resync. Before `make sync-cloud-worker-skills`, the operator must
enumerate removals and preserve intentional downstream forks, including
`## ESCALATE Is Terminal`; a naive regeneration previously threatened to delete
that section.

This decision changes no skill, so it requires no cloud-worker resync. The
documentation changes still flow through the normal bundled-plugin staging
step. That staging is a separate fenced operation and must not overwrite
reviewed generated work already in the index.

## Alternatives rejected

- **Require every prohibition to inline the complete exception procedure.**
  Rejected because repeated flags, field names, and enforcement details create
  avoidable drift sites. Exact deferral preserves discovery without copying the
  procedure.
- **Keep one canonical procedure and leave other artifacts silent.** Rejected
  because a reader who does not know an exception exists cannot decide to look
  for it. This is the failure the decision addresses.
- **Permit a generic “see also.”** Rejected because it does not announce an
  exception, its applicability, or where the authoritative procedure lives.
- **Apply the rule only to skills.** Rejected by measurement: five documents
  state the same actionable prohibition and were missing the same exception.
- **Add waiver text to all skills for consistency.** Rejected because 14 of the
  16 skills state no authorship-continuity prohibition. Unanchored exception
  prose would widen scope and create new synchronization surfaces.
- **Record only a load-bearing source comment.** Rejected because the audience
  is future skill and documentation authors, who would not encounter a comment
  hidden in one implementation package.
