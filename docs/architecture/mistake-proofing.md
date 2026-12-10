# Mistake-proofing with poka-yoke

Poka-yoke is the manufacturing practice of preventing predictable mistakes at
their source. In Weft's software factory, typed operations, constrained authority
and admission checks play the role of fixtures and interlocks. A recurring
instruction to remember a constraint or sequence is a candidate for better
process design.

This is the repository expression of the cross-project guidance approved by the
operator on 2026-10-30. It applies to Weft's implementation, plugins, agent-facing
interfaces and delivery process. It does not approve individual designs, change
runtime policy or certify that the safeguards described below have shipped.

## Prefer prevention at the effect boundary

First try to remove the opportunity for error: derive a fact from one authoritative
representation, use a typed operation, choose a safe default, constrain authority,
or sequence dependent operations automatically. Otherwise refuse the invalid
operation at the earliest enforceable boundary before its harmful effect.

Name the effect precisely: an unauthorized read or write, a queue entry, an engine
launch, publication, deletion, or a false success report. A check after that effect
may detect the mistake but cannot claim to have prevented it. A preflight can help
the caller recover early; changing preconditions must also be enforced at the
effect through the existing transaction, version check or authority fence.

| Mechanism | What it can claim | Example |
|---|---|---|
| Prevention | The invalid effect cannot occur through the covered paths | Admission refuses an unsupported engine before queue insertion or launch |
| Detection | The mistake or its consequence is observed | A reconciler finds an inconsistent task record after it was written |
| Advice | The caller is told what to do | A skill tells an executor to report readiness to its coordinator |

These roles complement one another. Document the actual coverage and exclusions;
a skill sentence, keyword check or post-effect observer is not an authorization
boundary. Do not expand a claim merely because its test passes.

## Design within the existing owners

Core owns neutral execution mechanisms; plugins own domain policy. Reuse the
existing dispatch, lifecycle, storage and authority paths rather than adding a
parallel safety framework. CLI, MCP, workers and retries must reach the same owner
where they perform the same operation. Enumerate the real paths before claiming
complete coverage.

Keep the following in the task's existing acceptance criteria and the design's
existing sections, in proportion to the change:

1. **Mistake and effect:** what foreseeable action is invalid, and what is the
   first harmful effect?
2. **Owner and invariant:** which component enforces the rule, on which entry
   paths, and at what boundary? How are concurrent changes fenced?
3. **Evidence:** attempt the mistake through a real entry path and observe that
   the harmful effect did not occur. Include a valid control that still succeeds
   and a mutation that removes the protection and makes the test fail.
4. **Unavailable evidence:** required evidence that cannot be evaluated is not
   permission or success. Return a typed refusal or explicit unknown, with a
   recovery action. Preserve the workflow's declared unavailable policy.
5. **Limits and recovery:** say whether the mechanism prevents, detects or advises,
   what it excludes, and how an authorized operator recovers without losing history
   or overriding an existing decision.

Prefer automatic safe behavior and progressive disclosure to additional routine
confirmations or blanket refusals of legitimate work. Subjective design quality
still needs judgment; state human/reviewer obligations that cannot be enforced.
Discover sanctioned exceptions before adding an absolute rule:
[ADR 0002](../adr/0002-sanctioned-exception-discoverability.md).

## Evidence that earns the claim

A refusal string alone does not prove containment. For an unsupported engine,
check that no queue row or launch was created, then prove a supported request
still runs. If a retry or concurrent update can reach the effect, include that
path in the evidence or explicitly exclude it from the claim.

Use the existing [mutation-proof method](mutation-proof-method.md) and
[guard proof inventory](guard-proof-inventory.md); do not build a second proof or
telemetry system for this principle. Removing the guard must fail the relevant
assertion, not merely break compilation. Scope evidence to the tested revision,
configuration and entry paths. A prose-presence test can prove a phrase is present,
not that an agent obeys it. Before designing a new verification representation,
prove it can express the real corpus as required by
[ADR 0016](../adr/0016-a-verification-surface-must-be-shown-expressible-before-it-is-built.md).

## Examples to adapt to an existing task

These are design examples, not a shipped-feature inventory:

- Derive engine admission from the same supported-engine configuration used by
  the worker. Refuse an unsupported choice before queue insertion or launch.
- Declare a guard once and generate its build and hook wiring. Use an independent
  completeness check so a guard omitted from the declaration is detectable.
- Derive or validate task, project and release ownership at the write boundary,
  preserving history instead of repairing contradictory records silently later.
- Where caller authority is available, enforce completion authority in the
  operation. Match role guidance to that boundary; a prompt does not grant rights.
- Bind review evidence to the revision and configuration it evaluated, so a later
  change cannot silently reuse approval for different work.

Apply the principle to existing scoped work before opening duplicates. Reconcile
stale task premises against current implementation before dispatch. Keep security,
admission, record integrity, verification and recovery work in their appropriate
releases; the shared principle is not a new unbounded release.

## Related contracts and authoring guidance

- [Task mutation](task-mutation.md) and [parameter consumption](parameter-consumption.md):
  typed writes and admission boundaries.
- [Runner contract](runner-contract.md) and [lease lifecycle](worker-lease-lifecycle.md):
  terminal reporting, ownership and fencing.
- [Gate authoring](gate-authoring-surfaces.md): declarations, callable checks and
  unavailable-policy semantics.
- [Acceptance criteria](../../sdlc-contract/docs/acceptance-criteria.md) and
  [design documents](../../sdlc-contract/docs/design-documents.md): the short form
  served to agents by the active SDLC plugin.
