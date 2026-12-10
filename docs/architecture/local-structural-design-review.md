# Local structural design review

The bundled weft-local `designs review` checks document structure, applies security
heuristics, and looks for references to matching human decisions in the task's
project. The dispatched design artifact hook runs the same checks. An
unaddressed decision yields a MEDIUM finding and `needs_revision`. A successful
search with zero matches reports Constraint Coverage as unevaluated. A failed
or partial lookup yields `unable_to_evaluate`.

A complete run without blocking findings can record
`STRUCTURAL_PRECONDITION_PASSED`. Independent attestation supplies approval.

The response declares `review_scope: structural`, `review_method: rule_based`, the ordered `checks_run` and per-check completion in `check_results`. It omits `score`, sets `content_evaluated: false` and `approval_required: true`, and carries explicit `status_transition: null`. Async completion indicates completion of those rules, not approval. Diagnostic limitations identify what the rules cannot evaluate.

All outcomes leave task and design records unchanged, including their timestamps and status history. Creating or storing a design still has its separate design-ready transition. A review receipt is append-only evidence bound to the design snapshot by design identity, update time and content hash. Its versioned `design_structural_review` marker prevents approval consumers from accepting it even under a mislabeled approved verdict. Unmarked historical approved evidence remains a compatibility boundary; this change does not authenticate it retroactively.

A new approval requires an independent `designs attest` against the latest
passing receipt for the same revision. The receipt must record the completed
decision check. Rerun `designs review` if a pending receipt predates the check.
The independent reviewer verifies whether applicable decisions are followed.
If independent review is unavailable, weft-local provides a separate
[audited operator override](local-design-attestation.md#audited-operator-override).
