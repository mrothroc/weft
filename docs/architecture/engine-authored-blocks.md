# Engine-authored blocks: strict schemas, correctable refusals

Weft distinguishes wire contracts between its own components from blocks an
engine authors. Both use closed, strict schemas; the difference is what a
malformed value means at the boundary.

## Wire contracts stay strict

Protocol and storage values exchanged between weft components are strict because
both sides ship together. Daemon parameters and results, plugin stdio frames,
execution credentials, the `WorkflowGateInput` gate evidence envelope with its
workspace snapshot, and gate results refuse unknown fields, duplicate or
case-folded keys, null required members and trailing values. An
unknown wire field is an incompatible peer, not user content to reinterpret;
the refusal is `INVALID_PARAMS` or `strict_json_upgrade_required`. The existing
strict-decode tests pin this contract, including
`TestEvidenceCaseVariantOverride` in `runevidence`.

## Engine-authored blocks

Two engine-authored blocks are closed schemas too. Unknown fields, duplicates,
nulls, oversized or placeholder text and broken framing are never accepted as
valid evidence. They differ in what a refusal does:

- **Independent design verdict artifact (`design-verdict.json`).** Strictly
  decoded as the closed version 1 verdict object. An unknown finding severity is
  one rewritable refusal: the same stage gets one fresh reviewer visit on the
  same pinned input with the diagnostic as feedback, consuming a lease rerun
  credit; another invalid verdict escalates as
  `ARTIFACT_VERDICT_REWRITE_EXHAUSTED`. Malformed JSON, wrong pins, wrong
  references and stale revisions remain fail closed. This is the policy in
  [independent-design-stage.md](independent-design-stage.md).
- **Managed completion `<weft-no-change>` block and structured
  `{"no_change": <payload>}` artifact.** Optional evidence declaring that a
  managed run produced no changes. The closed version 1 payload refuses unknown
  fields, duplicate keys, placeholder values, wrong types and limits, exactly as
  [managed completion evidence](../../plugins/weft-local/docs/managed-completion-evidence.md)
  describes. Beside a changed tree, a malformed or contradictory declaration is
  not an infrastructure error: the prerequisite returns a HIGH
  `completion_evidence` finding to the engine under the run's existing revision
  budget, with no separate retry counter, so completed work is not discarded. If
  the budget runs out, the run ends in its ordinary rejected or escalated
  outcome and the committed work stays retained on the result branch. Beside an
  unchanged tree, malformed declarations still refuse as malformed run evidence:
  there is no completed work to preserve and the block is the only production
  evidence.

Ignoring unknown fields with a recorded warning was rejected for both blocks.
The schemas are closed so an engine cannot silently widen evidence or drift from
the prompt contract; bounded correction for a known slip preserves strictness
without throwing away committed work.
