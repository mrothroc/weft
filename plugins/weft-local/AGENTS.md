# plugins/weft-local — the bundled SDLC plugin

The default SDLC provider (its components are declared in `plugin.yaml`), shipped
inside the host binary and served over stdio. All SDLC vocabulary lives here or in
`sdlc-contract/`; core owns none of it. Packaging and precedence:
[bundled-plugins.md](../../docs/architecture/bundled-plugins.md).

## What bites

- **Required fields are enforced once, at dispatch.** `Plugin.HandleRequest` refuses
  a missing, `null` or blank schema-required field with `INVALID_PARAMS` before any
  handler, precondition or store access (`required_fields.go`). The lists come from
  `schemas/<tool>.json`: change the schema, not Go. `isBlank` is the one blank rule.
  Cross-field one-of rules stay in handlers, each with a row in
  `TestSchemaRequiredFieldsAcceptAlternativeShapes`.
- **Every supplied parameter must be consumed by its action**, or it is refused.
  Both contracts, and why an empty id once listed every row in the store:
  [parameter-consumption.md](../../docs/architecture/parameter-consumption.md).
- **A non-Go change here does not reach a user until you restage.** After editing a
  schema, `plugin.yaml`, a doc or a skill, run `make stage-bundled-package` and commit
  both: [bundled-plugins.md § bundled staging](../../docs/architecture/bundled-plugins.md#bundled-staging-the-drift-you-can-merge).
- **The store has one opener and one lazy handle**: `internal/storeinit`
  ([AGENTS.md](internal/storeinit/AGENTS.md)). A missing store is read as empty
  only when the host grants it for the project's own store path; every other
  caller opens and migrates:
  [boot-and-store-safety.md](../../docs/architecture/boot-and-store-safety.md).
- **Every task write goes through a typed command and one compare-and-swap path**
  in `internal/service`: [task-mutation.md](../../docs/architecture/task-mutation.md).
- **`designs review` never approves.** It is a structural precondition: no score,
  `status_transition: null`, and the task and design are unchanged. Approval comes
  from `designs attest` by a reviewer who is neither the design's author nor
  the task's current claimant. If independent review is unavailable, the local
  operator can use the [audited override](../../docs/architecture/local-design-attestation.md#audited-operator-override).
  Every approval path resolves through `internal/designapproval`, and every design status change asks the one
  runner in `internal/designtransition`; a guard there fails on a second runner. The structural design gate never passes on its own,
  and a non-structural `design_review` result is refused:
  [local-structural-design-review.md](../../docs/architecture/local-structural-design-review.md),
  [local-design-attestation.md](../../docs/architecture/local-design-attestation.md).
  Inside a dispatched run, the independent reviewer stage attests through the
  artifact hook under a host-issued reviewer principal; the public `designs attest`
  refusal for a locked task stays as it is:
  [independent-design-stage.md](../../docs/architecture/independent-design-stage.md).

Per-package orientation: [`pluginserver/`](pluginserver/AGENTS.md) (stdio server,
leases, worker binding), [`internal/service/`](internal/service/AGENTS.md) (task
mutation), [`internal/gates/`](internal/gates/AGENTS.md),
[`internal/storage/sqlite/`](internal/storage/sqlite/AGENTS.md),
[`internal/releasecode/`](internal/releasecode/AGENTS.md) (release-scoped review
evidence), [`gates/code/`](gates/code/AGENTS.md) (the code-review checks).
