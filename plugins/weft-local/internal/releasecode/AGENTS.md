# releasecode — release-scoped code-review evidence

The provider-neutral contract for the evidence a release-scoped code review records, and
the Git reads that bind it to a commit. The scoped `code.review` handler
(`handlers_code_release.go`) writes it through `internal/service`; the `release_shipped`
gate (`internal/gates/release_shipped.go`) decodes and validates it.

Full docs:
- [code-review-invocation.md](../../../../docs/architecture/code-review-invocation.md) —
  the scoped call, evaluator coverage and reviewer policy.
- [verification-pipeline.md](../../../../docs/architecture/verification-pipeline.md) —
  completeness accounting and the HIGH/CRITICAL veto.
- [release-deploy-ceremony.md](../../../../sdlc-contract/docs/release-deploy-ceremony.md) —
  the deploy gate that consumes the evidence.

## What bites

- **weft-local checks the latest attempt per reviewer.** Even an unfinished
  attempt supersedes earlier evidence for that slot. Without `weft-review.yaml`
  a complete static pass suffices. A declared policy also requires at least one
  judge. Every recorded reviewer can veto, including optional reviewers.
- **Release V2 evidence binds the request digest.** The gate in
  `internal/gates/release_review_v2.go` validates the stored request and verdict
  against the policy, deploy commit and root. V1 rows are historical.
  On `release_review_required`, rerun the release review.
- **Check the roster in the attempt request.** The producer compares declared
  bytes with Git blobs at HEAD, using the base for deletions. Equal commits
  denote declared HEAD files only. See the [scope rules](../../../../docs/architecture/code-review-invocation.md).
- **Changing a field changes a stored contract.** Evidence is persisted as JSON in
  `review_results`; bump `Version` for an incompatible shape and follow the storage
  rules in [the SQLite store's AGENTS.md](../storage/sqlite/AGENTS.md).
- **Each row’s owner must match the active `review:code` provider.** The weft-local
  deploy gate checks both plugin ID, component and discovery source against host runtime
  context before accepting approval or deferrals. After a provider change, run
  a fresh release-scoped review even if the commit is unchanged.
