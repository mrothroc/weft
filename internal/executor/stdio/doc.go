// Package stdio implements executor.Executor for any external binary speaking
// the executor JSON event protocol over stdin/stdout: the host writes a single
// ExecuteRequest line to the subprocess's stdin, then reads newline-delimited
// JSON events (progress, complete, failed, escalate — defined in
// internal/executor/protocol.go) from its stdout until the process exits.
//
// This package is the single, canonical driver for that protocol. The
// legacy duplicate at internal/executor/stdio.go was deleted (R3 A6); do not
// reintroduce a parallel line-protocol driver here or elsewhere.
//
// # Executor envelopes and shared framing
//
// core/plugin/transport is the host↔plugin wire protocol: a `type`-keyed
// request/response envelope with request_id correlation, an init/init_response
// handshake, component/method routing, and an explicit shutdown message,
// shared by both sides of the link so host and plugin cannot drift. The
// executor protocol is a deliberately different contract, kept separate on
// purpose:
//
//   - Different audience. External executor binaries are not weft plugins.
//     They implement a one-shot contract — one process, one execute request,
//     a unidirectional event stream, lifetime bounded by process exit. There
//     is no handshake, no capability negotiation, no multiplexing, and no
//     request correlation to share with the plugin transport.
//
//   - Different envelope. Events are keyed by `action` (see
//     executor.MessageEnvelope), not by `type`; the schemas are the executor
//     event types, not transport.Request/Response.
//
//   - Different error posture. This protocol is lenient: malformed JSON and
//     unknown actions are skipped (see parseAndValidate) so an executor that
//     prints stray diagnostics to stdout does not kill the run. transport is
//     strict: a bad frame is a protocol failure.
//
//   - Shared line reader. transport.Reader accepts stdout lines up to 16 MiB,
//     drains an oversized line, and returns a typed FRAME_TOO_LARGE error. The
//     adapter emits a FailedEvent for that line and continues reading.
//     Cancellation closes the pipe to unblock the reader.
//
//   - Wire compatibility is frozen. External executor binaries in the wild
//     speak this exact byte format; any framing change must remain
//     byte-compatible, which rules out converging on transport's envelope.
//
// If the two contracts ever genuinely converge (e.g. executors become
// plugins), revisit this decision rather than layering an adapter. Full wire
// contract and rationale: docs/architecture/executor-stdio-protocol.md.
package stdio
