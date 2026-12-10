# Public daemon contracts

This package is the declaration owner for the provider-facing receipt, ad hoc,
range-position, lifecycle, workflow, artifact, scheduler and worker contracts. It sits beside
`plugin/transport`; framing and original error evidence remain there. Core never
imports host `internal/` packages. The canonical JSON profile is specified in
[doc.go](doc.go) and pinned by shared vectors in `conformancetest`.

- Decode requests and responses with the operation-specific decoder at each
  ingress. Keep identity matching, original-error evidence and strict JSON refusals.
- `wire_pin_test.go` pins public literals and both declared and emitted keys.
  A pin failure requires a protocol/versioning decision, not a new expectation.
- Each method has one declaration owner. `lint-daemon-method-consts` derives
  vocabulary from this package and the retained host package, checking each
  against the other's declarations.
- `DecodeLifecycle` takes an explicit extension for retained host DTOs. Never
  add package-global validators or init registration. Scheduler codecs explicitly
  pass their pure validator. WorkItem/FrontierWindow are owned wire records;
  queue authority and credentials remain internal. The shared worker wire subset
  includes lease, renew/decline, loss, run state and terminal reports.
- Providers call `conformancetest.Run`; artifact providers also call
  `RunArtifactHooks`, and scheduler providers call `RunScheduler`. The separate-module test executes offline against a temp
  core copy with no root-module dependencies; missing resources fail, never skip.

See [daemon protocol](../../../docs/architecture/daemon-stdio-protocol.md) and
[core orientation](../../AGENTS.md).
