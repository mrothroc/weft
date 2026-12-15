# ADR 0027 — Composable release review

Status: Proposed

- **Date** 2026-12-12
- **Decisions** KB e62f47ca, d2fd72dc, cd7956ac, 205b4557 and 9560c660
- **Related** [ADR 0008](0008-review-owner-ranks-by-declared-gate-types.md), [ADR 0016](0016-a-verification-surface-must-be-shown-expressible-before-it-is-built.md)

## Context

Projects want their own reviewer to judge releases and individual changes.
Replacing the bundled provider can lose static checks. Running a command
separately leaves no evidence at deploy. Neither a structural pass nor
empty script output establishes independent judgment.

KB cd7956ac binds evidence to the active workflow owner's review provider.
KB d2fd72dc requires independent judgment after static checks for projects
that declare a review policy (KB 9560c660). KB e62f47ca
puts composition and policy with the owner. KB 205b4557 requires one
reviewer contract for both uses.

## Decision

### Publish providers

Add `composable: true` to a capability declaration in either manifest
format. Omission means false. Only active component owners contribute.
Keep ADR 0008 component selection. The registry's `Providers(name)` returns
copies ordered by `Precedes`, highest source rank first (project, user or
installed, embedded, bundled), then ascending plugin ID and component.
Publish that order in the existing V1 runtime-context lists.

All true publishes every distinct provider. All false publishes only the
winner. Mixed declarations invalidate publication and refuse activation or
reload until corrected. Scalar lookup selects the first record. Core carries
the declaration. The host neither chains providers nor interprets verdicts.

### Compose in weft-local

Keep `review:code` singular. Its active owner runs reviewers contributing
`review:reviewer-v1`. Weft-local reads tracked `weft-review.yaml` at the
target commit. Version 1 defines ordered `reviewers` with stable IDs, kinds
and provider bindings, and `required` IDs. In a declared file, put static
first and require static and at least one independent judge. On confirmed
absence, declare `static` then `attest` and require only `static` (KB 9560c660).
Refuse invalid configuration. Run serially until refusal, inability or
pending attestation.

Both ends use `wefthq.dev/weft/plugins/weft-local/reviewer` to decode JSON
V1. Bind project, release or run/task/transition, base, head, absolute root,
task and file rosters and guidance by input digest. Responses echo it and
carry disposition, findings with severity and file, summary, identity,
model and trust kind (`external`, `deterministic` or `human`). Timeout,
crash and invalid output yield retryable inability. Reuse every recorded
verdict on identical inputs, including refusals.

Invoke a matched command provider's one-shot executable under
`script_runner` confinement. A workflow binding can select the same
script and contract. Keep direct JSON Lines support. Run evaluations
cannot authorize release deployment.

### Decide at deployment

Store Version 2 release evidence per reviewer with owner and contributor
identities and sources, request, policy digest, coverage and outcome.
The latest attempt per release and reviewer wins, including incomplete
attempts. `code attest` records human or agent judgment under this policy.

At the status write, `release_shipped` reconstructs the policy, commit,
task membership, claimants and file coverage. Verify each required row and
each recorded optional row against that scope and both active providers.
Require structural completion. Each judgment must be independent of all
claimants and declared author models.

Keep the [audited deferral path](../maintainer-guide.md#deploying-a-release).
Check HIGH and CRITICAL across all current rows, including optional reviewers.
One approval cannot offset another row's veto. Only a complete, eligible
`NEEDS_REVISION` row can satisfy its slot through deferrals. Every blocker
must have its own valid deferral bound to that reviewer, result, attempt
and finding. Only HIGH in code quality, testing, best practices or file
integrity qualifies. CRITICAL never qualifies
(`plugins/weft-local/internal/gates/release_deferrals.go:92–105`).
Commit the audits with the deploy transition. Preserve the original verdict
and keep the audited release-wide emergency bypass separate.

`releases get` shows reviewers, findings and the recorded decision.
Display Version 1 as historical without conversion. Keep the task-result
evidence format unchanged.

## Consequences

The host and codec can merge independently. Ship the producer and gate
together. Projects opt into mandatory independent review. Old evidence or
provider replacement can require fresh review. The stamp proves admission
topology. Operators still trust installed commands and declared identities.

## Alternatives rejected

- Replacing the whole owner loses composition. A host chain imposes policy
  on unrelated capabilities.
- An aggregate approval can hide a veto. Upgrading old rows invents missing
  coverage and identity.
- Interpreting silence as approval makes adapter failure dangerous. Separate
  codecs let identical responses acquire different meanings.

## Amendment · 2026-12-15

KB 9560c660 preserves the weft-local deploy rule for projects without
`weft-review.yaml`. Requiring a second reviewer would change that rule for
every user, including solo users who have no second reviewer. A complete
static pass alone satisfies the code-review check. To require independent
review, declare `attest` or a command reviewer and include its ID in `required`.

Keep `attest` second. Task attestation accepts only static followed by
attestation. One default gives tasks and releases the same policy and digest.
Weft-local constructs it directly. The parser still refuses a file requiring
only static. Accepting such files is a separate feature.

Only a missing optional review can be skipped. Validate a recorded
attestation at deploy. Its HIGH and CRITICAL findings veto deployment.
Only eligible HIGH findings can be deferred. This covers a reviewer a file
declares but does not require. Without the file nothing opens or records an
optional release attestation, so release attestation is opted into through
`weft-review.yaml`. The default's `attest` slot serves task attestation.

Changing `required` changes the default digest. Attesting a task review
recorded under the old default returns `policy_mismatch`. Rerun the task
review at the same head and use the new review and input IDs. Releases are
unaffected until the producer starts writing per-reviewer attempts.
