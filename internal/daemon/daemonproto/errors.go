package daemonproto

import (
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
)

// Protocol-error codes carried in transport.ProtocolError.Code on the daemon
// component. The host maps a subset of these back to neutral sentinel errors
// (executor.ErrNoTasks, daemon.ErrNoWork, ...) — that mapping is client
// policy and stays host-side; only the code vocabulary is wire contract.
const (
	// Generic request faults. The semantic generic codes live canonically in
	// core/plugin/transport (the package that owns the wire error type);
	// daemonproto re-uses them rather than re-declaring the literals, so the
	// vocabulary has a single declaration site.
	CodeNotFound     = transport.ProtocolCodeNotFound
	CodeUnauthorized = transport.ProtocolCodeUnauthorized
	// CodeInternal re-uses the transport framing fallback constant so "INTERNAL"
	// has one declaration site, while wire_pin_test.go still pins that exact
	// daemon wire value.
	CodeInternal = public.CodeInternal

	// Progress acknowledgments distinguish rejected writes from no usable answer.
	CodeReportRefused     = "REPORT_REFUSED"
	CodeReportUnavailable = "REPORT_UNAVAILABLE"

	// Plugin store bootstrap failure (lazy first-request open).
	CodeStorageInitFailed = "STORAGE_INIT_FAILED"

	// Worker-surface codes (mapped to executor sentinels by the host).
	CodeNoTasks       = "NO_TASKS"
	CodeNoTask        = "NO_TASK"
	CodeQueueEmpty    = "QUEUE_EMPTY"
	CodeNotRegistered = "NOT_REGISTERED"
	CodeUnhealthy     = "UNHEALTHY"

	// Scheduler-frontier codes (mapped to daemon.Queue sentinels by the host).
	CodeNoWork        = "NO_WORK"
	CodeLeaseConflict = "LEASE_CONFLICT"

	// Gated-transition evaluator faults (a business denial is allow=false in
	// the result body, never a protocol error).
	CodeUnknownPrecondition = "UNKNOWN_PRECONDITION"
)

// Worker response faults use the existing protocol code and typed details vocabulary.
const (
	ErrorKindMalformedLease    = public.ErrorKindMalformedLease
	ErrorKindNilDaemonResponse = public.ErrorKindNilDaemonResponse
)
