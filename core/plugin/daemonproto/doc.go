// Package daemonproto declares the provider-facing daemon dispatch, lifecycle,
// ad hoc, range-position, workflow, artifact and worker wire contracts. Providers in
// separate modules use the same DTOs, strict decoders and digest rules as the
// host. Framing and original error-envelope evidence belong to plugin/transport.
// The worker subset covers lease acquisition, renewal, decline, loss, run state
// and terminal reports. Host queue/frontier machinery and credentials stay internal.
//
// Optional pool options resolution uses DecodeResolvePoolOptionsParams,
// DecodeResolvePoolOptionsResult and DecodeResolvePoolOptionsRefusal.
// Providers can exercise the wire with conformancetest.RunResolvePoolOptionsWire.
//
// # Canonical JSON and receipt digests
//
// DispatchRequestDigest accepts one strictly validated, non-null JSON object.
// It decodes with encoding/json.Decoder.UseNumber and marshals the resulting
// map with encoding/json.Marshal, then SHA-256 hashes those bytes and returns
// lowercase hexadecimal. This is the existing Go profile, not numeric-value
// normalization: numeric lexemes are preserved, including decimal fractions,
// exponent spelling and negative zero. Thus 1, 1.0 and 1e0 have different digests.
// Object keys are sorted lexicographically by their decoded Go strings (UTF-8
// byte order), before escaping; array order is preserved. Insignificant input
// whitespace is removed. The output has no indentation, inter-token spaces or
// trailing newline; spaces inside string values remain significant.
//
// String escape spellings are decoded before marshaling. Go's normal JSON
// escaping applies: quotes, backslashes and control characters are escaped;
// HTML-sensitive ampersand and angle brackets become lowercase Unicode escapes;
// U+2028 and U+2029 are escaped too. Ordinary Unicode is emitted as UTF-8, and
// slash is not escaped. There is no Unicode normalization. Distinct composed and
// decomposed strings remain distinct. Invalid UTF-8 and duplicate keys are
// refused by strict validation before canonicalization.
//
// Explicit null and absent object members remain distinct. Digest convenience
// functions first marshal their declared DTOs, so their JSON tags decide which
// optional values are omitted; canonicalization does not invent omitted fields.
// The private semantic JSON comparison also uses UseNumber: it ignores object
// key order and whitespace, but compares number lexemes rather than floats.
// The conformancetest package publishes golden canonical bytes and digests
// captured from this implementation so providers can reproduce the profile.
//
// # Validation extensions
//
// Fixed operation decoders require no registration or global state. The generic
// DecodeLifecycle entry point accepts explicit semantic extensions for retained
// host DTOs and pure contract-specific validation. Strict syntax and required-field presence are
// always checked before that extension. A handled extension result replaces
// generic semantics only for the supplied type; other values use ValidateLifecycle.
// Scheduler codecs explicitly supply their pure semantic extension, including
// lease and gate-record validation. WorkItem and FrontierWindow own the wire
// representation; queue interfaces, lease authority and host behavior remain
// internal behind explicit adapters. Scheduler providers run RunScheduler in
// conformancetest; its fixture controls do not add production authority hooks.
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
