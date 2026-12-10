# Host daemon contracts

This package owns retained host worker envelopes and queue adapters. Public
run-contract, guarded enqueue, redispatch, dispatch, lifecycle, ad hoc, workflow,
artifact, scheduler and worker lease, renew/decline, loss, run-state and terminal
contracts live in `core/plugin/daemonproto`; import their declarations directly, with no alias
shim or copied codec. See [declaration ownership](../../../docs/architecture/daemon-stdio-protocol.md#declaration-ownership).

Exception (tracked as a follow-up): the names published to core by the
guarded-enqueue publication are temporarily aliased or delegated in the host
package; no other alias or copied codec is permitted. The retired method constants
and request types are also temporarily re-exported in `internal/daemon/dispatch_payload.go`.
`TestDaemonprotoPublicationBoundary` pins the allowed names in each source file.

Published names: `MethodRunContract`, `RunContractVersion`, `WorkerRunContractVersion`,
`RunContractResult`, `PoolAdmissionDedupContract`, `DecodeRunContractResult`,
`MethodEnqueue`, `EnqueueParams`, `EnqueueResult`, `EnqueueAdmissionFacts`,
`DecodeEnqueueParams`, `DecodeEnqueueResult`, `DecodeEnqueueResultForNamespace`,
`DecodeEnqueueAdmissionFacts`, `DecodeGuardedEnqueueParams`, `DecodeGuardedEnqueueResult`,
`DecodeParams`, `DecodeDaemonResponse`, `ExecutionRefusal`, `ValidatePoolExecutionContract`,
`SupportedWorkerRunContract`, `WorkerBindingContractVersion`, `ValidateWorkerRunFrame`,
`ValidateWorkerRunJSON`, `CodeInternal`, `ErrorKindMalformedLease`, `ErrorKindNilDaemonResponse`,
`RedispatchClaimant`, `MethodTaskReopenForRedispatch`, `MethodTaskRestoreEscalated`,
`TaskReopenForRedispatchParams`, `TaskRestoreEscalatedParams`, `DecodeRetiredDispatchParams`
and `RetiredDispatchMutation`.

- Wire pins remain literal for host-owned declarations; public pins run in core.
  Mixed worker-envelope pins check the composition across that boundary.
- Public workflow-start failure kinds/types and encode/decode codecs live only in
  `core/plugin/daemonproto`; do not mirror them here. Dispatch owns their host
  classification and read retry policy. `DecodeProgressReportError` retains the
  distinct lifecycle contract: REPORT_UNAVAILABLE is an uncertain acknowledgment,
  not an automatic resend request. The host uses scheduler state commands rather
  than `lifecycle_workflow_state`, since replaying a traversal may repeat effects.
- `BoundWorkerWorkflowStateParams` embeds the public traversal payload and the
  public execution binding. Keep its flat JSON keys and presence semantics.
- Scheduler wire records and validators live in core. The explicit queue adapters
  convert both ways; they do not check or grant authority. Preserve the original
  queue acquisition for conditional rollback. BindLease is a host free function.
- Worker request decoders still reject missing identifiers/partial leases. Empty
  or null lease results keep their no-work compatibility.
- Queue authority, guarded acceptance effects, worker credentials, settlement and host
  runtime policy remain internal. Moving a pure DTO does not publish those rules.
