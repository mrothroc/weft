// Package roster builds the local worker pool roster for `weft worker list`
// (CLI) and the MCP `worker list` action from the NON-SECRET runtime registry
// (internal/worker/runtimeregistry).
//
// Liveness is IDENTITY-VERIFIED, not a bare Signal(0): a live PID is only
// "alive" if the running process's kernel start time and exe still match the
// recorded entry, so a recycled PID is reported dead rather than falsely alive.
//
// This package deliberately lives OUTSIDE internal/cli so the domain-neutral MCP
// surface (internal/mcp) can reuse the exact same roster core without importing
// the CLI package (internal/cli imports internal/mcp, so the reverse is a
// cycle). Both surfaces call Build; the CLI owns table rendering and the MCP
// tool owns JSON encoding.
package roster

import (
	"errors"
	"os"
	"sort"
	"syscall"

	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/internal/workerlabels"
)

// EvidenceLevel describes the source and strength of a roster verdict.
type EvidenceLevel string

const (
	EvidenceVerifiedLocal   EvidenceLevel = "verified_local"
	EvidenceLocalUnverified EvidenceLevel = "local_unverified"
	EvidenceRemoteReported  EvidenceLevel = "remote_reported"
)

const (
	// Local process verdicts. Fleet reports can also use StateUnknown.
	StateAlive   = "alive"
	StateDead    = "dead"
	StateUnknown = "unknown"

	// LocationLocal denotes this host. A fleet row can also report this location.
	LocationLocal = "local"
)

// probeFn reads a live process's identity. Overridable in tests; defaults to
// the real cgo-free OS probe.
var probeFn = procidentity.Probe

// isProcessAliveFn checks whether a process with the given PID is running.
// Overridable in tests; defaults to a Signal(0) existence check.
var isProcessAliveFn = func(pid int) bool {
	proc, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	// On Unix, Signal(0) checks for process existence without sending a signal.
	return proc.Signal(syscall.Signal(0)) == nil
}

// Row is a worker roster verdict and its display fields. The JSON tags are
// what the MCP `worker list` action emits.
type Row struct {
	WorkerID      string                           `json:"worker_id"`
	Location      string                           `json:"location"`
	Mode          string                           `json:"mode"`
	State         string                           `json:"state"`
	EvidenceLevel EvidenceLevel                    `json:"evidence_level"`
	Shape         string                           `json:"shape"`
	LastLeaseLoss *runtimeregistry.LeaseLossRecord `json:"last_lease_loss,omitempty"`
}

// Build turns runtime-registry entries into rows, computing identity-verified
// liveness for each. Rows are sorted by worker ID for stable, deterministic
// output. It never emits a synthetic `local:<executor>` row (that is executor
// capacity, not a process pool — a different question).
func Build(entries []runtimeregistry.Entry) []Row {
	rows := make([]Row, 0, len(entries))
	for _, e := range entries {
		verdict := state(e)
		evidence := EvidenceVerifiedLocal
		if verdict == StateUnknown {
			evidence = EvidenceLocalUnverified
		}
		rows = append(rows, Row{
			WorkerID:      e.WorkerID,
			LastLeaseLoss: e.LastLeaseLoss,
			Location:      LocationLocal,
			Mode:          mode(e.Mode),
			State:         verdict,
			EvidenceLevel: evidence,
			Shape:         shape(e),
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].WorkerID < rows[j].WorkerID })
	return rows
}

// state computes identity-verified liveness for one entry:
//   - PID not alive (Signal(0) fails)               -> dead (proven absent)
//   - probe reports definitively gone               -> dead (proven absent)
//   - alive but identity does not match             -> dead (PID reuse)
//   - alive and identity matches                    -> alive
//   - every other probe error                       -> unknown (never dead)
//
// Only proven absence renders dead. Exiting, exited-but-unreaped, not-yet-exec,
// unavailable arguments, unreadable/unverifiable identity, an unsupported
// platform, and unclassified probe errors leave a possibly-live process in
// unknown rather than falsely claiming it is dead.
func state(e runtimeregistry.Entry) string {
	if !isProcessAliveFn(e.PID) {
		return StateDead
	}
	live, err := probeFn(e.PID)
	if err != nil {
		if errors.Is(err, procidentity.ErrProcessGone) {
			return StateDead
		}
		return StateUnknown
	}
	want := procidentity.Identity{StartedAt: e.StartedAt, Exe: e.Exe}
	if !want.Matches(live) {
		return StateDead
	}
	return StateAlive
}

// mode renders the launch mode, defending against a hand-edited registry file
// with an out-of-contract mode value (List() skips malformed JSON but does not
// revalidate semantic fields).
func mode(m runtimeregistry.Mode) string {
	switch m {
	case runtimeregistry.ModeForeground, runtimeregistry.ModeHeadless:
		return string(m)
	default:
		return StateUnknown
	}
}

// shape derives the workspace shape from the recorded project_root using the
// shared workerlabels contract (not an ad-hoc literal), so the roster's notion
// of persistent vs ephemeral stays in lockstep with worker registration.
func shape(e runtimeregistry.Entry) string {
	return workerlabels.SelfHostedLabels(e.ProjectRoot)[workerlabels.LabelShape]
}
