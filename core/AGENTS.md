# core — orientation

**`core/` is a separate Go module** (`wefthq.dev/weft/core`, its own `go.mod`, listed
in the root `go.work`). The root module and `plugins/weft-local` import it; it never
imports back. Packages here are **domain-neutral** (no SDLC vocabulary), enforced by
`make lint-core-purity`. List packages with `go list ./...` from `core/`;
package-level orientation exists for [`executor`](executor/AGENTS.md) and
[`worker`](worker/AGENTS.md).

## What bites

- ⛔ **A compared timestamp in a SQLite `TEXT` column uses `timefmt.Format`, never
  `time.RFC3339Nano`.** `RFC3339Nano` is variable-width, so `.1Z` sorts after
  `.12Z`, and a `rowid` tiebreak does not rescue it. Wire encodings that are parsed
  back may keep `RFC3339Nano`; `timefmt.Parse` reads it deliberately. A grep names
  candidates, not defects: read the write path.
  [timestamp-encoding.md](../docs/architecture/timestamp-encoding.md)
- **Gate bindings are evaluated directly.** `transition.Run` and the workflow
  runner fold per-gate results through `gate.RunResult.Merge`; there is no
  separate gate-family runner. Keep one aggregation path so transition and
  workflow verdicts cannot drift.
- **One classifier, one policy resolver.** `core/gate.ClassifyEvaluationError` and
  `ClassifyUnavailability` decide "judge did not answer"; `ResolveUnavailablePolicy`
  is the only place an `on_unavailable` token becomes an action. Never add a second
  classification or switch on the token elsewhere, and `core/gate` never imports
  `core/process`.
  [gate-authoring-surfaces.md § Runtime](../docs/architecture/gate-authoring-surfaces.md#runtime-what-happens-when-the-judge-does-not-answer)
- **`core/process.RejectUnsupportedProjectGateBodies` has two callers** (the loader
  and `weft workflow show`), so authoring and runtime refuse the same files. Do not
  copy it. Per-field gate config meaning: [ADR 0004](../docs/adr/0004-gate-configuration-contract.md).
- **Both runners share one terminal, retention and audit contract**: which outcomes
  preserve the workspace, and why an escalation's `worktree_path` is for inspection,
  not re-entry. [runner-contract.md](../docs/architecture/runner-contract.md),
  [daemon-stdio-protocol.md § Workspace contract on escalation](../docs/architecture/daemon-stdio-protocol.md#workspace-contract-on-escalation)
- **A change here does not reach out-of-tree plugins until they re-vendor**, and
  embedders pin by pseudo-version. A phantom gopls import error in a worktree
  outside `go.work` is not a build failure.
  [maintainer-guide.md § modules](../docs/maintainer-guide.md#the-core-and-sdlc-contract-modules)

See also the root [`AGENTS.md`](../AGENTS.md) for capability ownership and
[`docs/plugin-equivalence.md`](../docs/plugin-equivalence.md) for what core owns
versus routes.
