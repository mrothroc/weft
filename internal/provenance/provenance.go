// File-level note: this file owns the domain-neutral provenance-reporter
// contract for provenance UX and diagnostics.
//
// CORE-IS-DOMAIN-NEUTRAL invariant:
//
//   - Field NAMES on ProvenanceStatus must NOT encode SDLC vocabulary
//     (no "design", "design_*", "*_design"). The trick test in
//     provenance_test.go enforces this: any field whose JSON key contains
//     "design" fails the test. The SDLC plugin populates VALUES with
//     plugin-specific strings (e.g. primer_status_detail="needs approved
//     design"), but the schema stays neutral so non-SDLC plugins (lab
//     notebook, RFC, spec) can reuse the surface without core-side
//     changes.
//
//   - PrimerStatus constants below are the canonical value set. Any
//     change forces an update to the agent-workflow-gates docs topic +
//     the plugin reporter + every downstream consumer. The set IS the
//     contract.
//
// This file deliberately contains NO references to the WorkSession model
// or storage interface — that wiring lives in plugin implementations of
// ProvenanceReporter. Core defines the SHAPE of the diagnostic; plugins
// own the data sourcing.
package provenance

import "context"

// PrimerStatus values are the stable contract documented in
// internal/mcp/docs/agent-workflow-gates.md; any change here must update
// that doc and the SDLCProvenanceReporter mapping table in lockstep.
const (
	// PrimerStatusOK means the provider evaluated its current provenance
	// policy and found no unmet prerequisite.
	PrimerStatusOK = "ok"

	// PrimerStatusMissing means the provider's current prerequisite policy
	// reports one or more required primers as unsatisfied.
	PrimerStatusMissing = "missing"

	// PrimerStatusDirtyBaseline means the session was opened against a
	// workspace with uncommitted changes (DirtyTreeHash non-empty).
	// Overrides any primer status because the work's diff is mixed with
	// pre-existing changes. Next action: commit or stash and restart.
	PrimerStatusDirtyBaseline = "dirty_baseline"

	// PrimerStatusSessionMismatch is RESERVED for future enhancement
	// (worker-handshake detection that the session opened at dispatch
	// time does not match the worker's actual git context). Current
	// implementations always return one of the other values for the
	// match dimension; this constant exists so future enhancements do
	// not require a schema bump. Documented in agent-workflow-gates.md.
	PrimerStatusSessionMismatch = "session_mismatch"

	// PrimerStatusNoActiveSession is returned when the reporter finds
	// zero active work sessions in the queried repo. Acts as a uniform
	// "nothing to report" row so callers never need to handle an empty
	// slice as a special case. NextAction is empty.
	PrimerStatusNoActiveSession = "no_active_session"

	// PrimerStatusUnknown means the reporter could not evaluate the
	// primer policy for this session (for example, policy evaluation
	// returned an error or the task referenced by the session could not be
	// loaded). "ok" must NOT be used for these cases because "ok" implies
	// the provider's current policy was checked and passed. Next action:
	// investigate policy_status_detail / logs. Adding this value is
	// additive per the CORE-IS-DOMAIN-NEUTRAL invariant above.
	PrimerStatusUnknown = "unknown"
)

// ProvenanceStatus is the operator-facing view of provenance state for a
// single active work session (or a synthetic "no active session" row).
// Field NAMES are domain-neutral by construction — the trick-test guard
// in provenance_test.go ensures no key encodes SDLC vocabulary. Field
// VALUES may be plugin-supplied (PrimerStatusDetail, NextAction).
//
// Surfaced by:
//   - AuthTool.handleStatus via the "provenance" key (and a top-level
//     primer_status mirror when exactly one active session exists)
//   - DaemonTool.handleStatus via "active_work_sessions"
//   - authconfig.Diagnostics.Provenance via the verbose-status branch
type ProvenanceStatus struct {
	// ActiveSessionID is the WorkSession ID of an active session. Empty
	// when the row represents "no active session" (PrimerStatus =
	// no_active_session).
	ActiveSessionID string `json:"active_session_id,omitempty"`
	// TaskID is the task the session was opened against (may be empty
	// for release-scoped sessions).
	TaskID string `json:"task_id,omitempty"`
	// ReleaseID is the release the session was opened against (may be
	// empty when the session is task-scoped only).
	ReleaseID string `json:"release_id,omitempty"`
	// AgentID is the agent that opened the session.
	AgentID string `json:"agent_id,omitempty"`
	// BaselineSHA is the workspace git commit recorded at session start.
	// Operators can compare to current HEAD to detect drift; the
	// reporter does NOT do that comparison (out of scope).
	BaselineSHA string `json:"baseline_sha,omitempty"`
	// StartedAt is the RFC3339 timestamp the session was opened.
	StartedAt string `json:"started_at,omitempty"`
	// PrimerStatus is one of the reserved PrimerStatus* constants. Always
	// populated — the row's purpose is to report this status. No
	// omitempty.
	PrimerStatus string `json:"primer_status"`
	// PrimerStatusDetail is a plugin-supplied human-readable explanation
	// of the status. Example (SDLC): "needs approved design". This field
	// is the LEGAL home for SDLC vocabulary in the JSON output — the
	// schema is domain-neutral, the detail string is plugin-specific.
	PrimerStatusDetail string `json:"primer_status_detail,omitempty"`
	// PolicyOwner is the plugin name that owns the provenance policy
	// producing this status (e.g. "weft-local").
	PolicyOwner string `json:"policy_owner,omitempty"`
	// NextAction is a plugin-supplied human-readable string describing
	// what the operator (or agent) should do to resolve a non-ok status.
	// Empty when PrimerStatus="ok" or no action is meaningful.
	NextAction string `json:"next_action,omitempty"`
}

// ProvenanceReporter answers "what is the current provenance state of
// work happening in this workspace?". Implementations live in plugin
// packages (e.g. SDLCProvenanceReporter in
// plugins/weft-local/internal/service/) and are wired into AuthTool /
// DaemonTool via the public plugin constructor.
//
// The interface is intentionally DOMAIN-NEUTRAL — no SDLC concepts and
// no work-session model imports leak through the signatures. Plugins own
// the data sourcing and vocabulary; core defines the diagnostic shape.
//
// Test: renaming "design" to "lab notebook" throughout an SDLC plugin
// must leave this interface signature and the ProvenanceStatus schema
// unchanged.
//
// Wiring:
//
//   - Set via AuthTool.SetProvenanceReporter / DaemonToolDeps.ProvenanceReporter
//   - The host wires the active plugin's implementation over the daemon
//     protocol surface (pluginruntime.NewProtocolProvenanceReporter); the
//     SDLC computation itself lives entirely in the plugin's internal tree
//   - nil (the default) disables provenance enrichment entirely; status
//     output omits the provenance fields (back-compat with plugins that
//     predate this interface)
//
// Callers MUST treat reporter errors as non-fatal — surface a sanitized
// error string under a dedicated "provenance_error" key, never block
// the status response.
type ProvenanceReporter interface {
	// ActiveProvenance returns one ProvenanceStatus per active work
	// session in the given repo. Empty repoRoot returns sessions across
	// all repos (used by daemon scoping when projectRoot is not known).
	//
	// When no active sessions match, the implementation MUST return a
	// single ProvenanceStatus with PrimerStatus="no_active_session" so
	// callers get a uniform "nothing to report" row (never an empty
	// slice). This keeps the operator surface predictable.
	ActiveProvenance(ctx context.Context, repoRoot string) ([]ProvenanceStatus, error)

	// PolicyOwner returns the plugin name that owns the provenance
	// policy (e.g. "weft-local"). Used by status formatters that need
	// the owner without fetching a full status row.
	PolicyOwner() string
}
