# releasecode — release-scoped code-review evidence

The provider-neutral contract for the evidence a release-scoped code review records, and
the Git reads that bind it to a commit. The scoped `code.review` handler
(`handlers_code_release.go`) writes it through `internal/service`; the `release_shipped`
gate (`internal/gates/release_shipped.go`) decodes and validates it.

Full docs:
- [code-review-invocation.md](../../../../docs/architecture/code-review-invocation.md) —
  the scoped call, what the local evaluator does and does not check, latest-wins.
- [verification-pipeline.md](../../../../docs/architecture/verification-pipeline.md) —
  completeness accounting and the HIGH/CRITICAL veto.
- [release-deploy-ceremony.md](../../../../sdlc-contract/docs/release-deploy-ceremony.md) —
  the deploy gate that consumes the evidence.

## What bites

- **The gate reads only the latest release-scoped row, in append order.** The handler
  writes an incomplete attempt row before evaluating and a terminal verdict only if that
  attempt is still the latest, so a fresh attempt supersedes an older approval.
- **`Validate` checks stored evidence.** Incomplete evaluation, a partial or
  replaced roster, unfinished per-file check counts, a scope mismatch or an unknown
  `Version` refuse. Never accept "zero findings" in place of `Complete`.
- **Evidence is bound to a commit, not to a working tree.** `VerifyCommit` requires a
  clean tree, matches every file to its Git blob, and re-reads `HEAD` before publication.
  Read files through `Blob`, never from disk.
- **Changing a field changes a stored contract.** Evidence is persisted as JSON in
  `review_results`; bump `Version` for an incompatible shape and follow the storage
  rules in [the SQLite store's AGENTS.md](../storage/sqlite/AGENTS.md).
- **The latest row must match the active `review:code` provider.** The weft-local
  deploy gate checks both plugin ID and discovery source against host runtime
  context before accepting approval or deferrals. After a provider change, run
  a fresh release-scoped review even if the commit is unchanged.
