// Package daemonproto owns host-only daemon wire contracts and adapters.
// Provider-facing dispatch, lifecycle, workflow, ad hoc and artifact contracts
// are declared in core/plugin/daemonproto. Host scheduler decoding supplies its
// explicit validation extension there. Host worker envelopes use the shared
// execution binding from core/plugin/daemonproto. Credentials stay in internal/worker.
//
// Import public declarations directly, with no alias shim or copied codec.
// No compatibility alias or mirrored declaration connects the two packages.
//
// Exception (tracked as a follow-up): the names published to core by the
// guarded-enqueue publication are temporarily aliased or delegated in the host
// package; no other alias or copied codec is permitted. The retired method constants
// and request types are also temporarily re-exported in `internal/daemon/dispatch_payload.go`.
// `TestDaemonprotoPublicationBoundary` pins the allowed names in each source file.
//
// Published names: `MethodRunContract`, `RunContractVersion`, `WorkerRunContractVersion`,
// `RunContractResult`, `PoolAdmissionDedupContract`, `DecodeRunContractResult`,
// `MethodEnqueue`, `EnqueueParams`, `EnqueueResult`, `EnqueueAdmissionFacts`,
// `DecodeEnqueueParams`, `DecodeEnqueueResult`, `DecodeEnqueueResultForNamespace`,
// `DecodeEnqueueAdmissionFacts`, `DecodeGuardedEnqueueParams`, `DecodeGuardedEnqueueResult`,
// `DecodeParams`, `DecodeDaemonResponse`, `ExecutionRefusal`, `ValidatePoolExecutionContract`,
// `SupportedWorkerRunContract`, `WorkerBindingContractVersion`, `ValidateWorkerRunFrame`,
// `ValidateWorkerRunJSON`, `CodeInternal`, `ErrorKindMalformedLease`, `ErrorKindNilDaemonResponse`,
// `RedispatchClaimant`, `MethodTaskReopenForRedispatch`, `MethodTaskRestoreEscalated`,
// `TaskReopenForRedispatchParams`, `TaskRestoreEscalatedParams`, `DecodeRetiredDispatchParams`
// and `RetiredDispatchMutation`.
package daemonproto
