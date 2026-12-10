package runtimeregistry

import (
	"errors"

	"wefthq.dev/weft/internal/procidentity"
)

// This file adds the identity-VERDICT layer that `weft worker stop` relies on to
// defeat PID reuse: before signalling a recorded worker it must confirm the live
// process holding that PID is genuinely the SAME process the registry recorded,
// not an unrelated process that happened to recycle the PID.
//
// The actual OS probe is NOT reimplemented here. It lives in internal/procidentity
// (shared with `weft worker list`), so liveness and kill-authorization judge "is
// this the same process" through ONE implementation and can never disagree. This
// layer only maps a probe result to a stop-specific 3-way Verdict, fail closed.

// ErrUnsupportedPlatform reports that this build cannot deliver a PID-reuse-safe
// signal (e.g. darwin has no pidfd), so the CLI must fall back to
// verify-then-kill-by-PID. Kept distinct from procidentity.ErrUnsupported (which
// is about the identity PROBE) because it governs the SIGNAL delivery path.
var ErrUnsupportedPlatform = errors.New("runtimeregistry: reuse-stable signal unsupported on this platform")

// Verdict is the outcome of comparing a registry Entry against the live process.
type Verdict int

const (
	// VerdictMatch: the live process IS the recorded worker (procidentity.Matches
	// true). AUTHORIZES a SIGTERM.
	VerdictMatch Verdict = iota
	// VerdictMismatch: a live process holds the PID but is definitively a
	// DIFFERENT process (procidentity.Matches false) — the recorded worker is gone
	// and its PID was reused. The caller must NOT signal and may prune the entry.
	VerdictMismatch
	// VerdictUncertain: identity cannot be confirmed — the probe failed for a
	// transient/permission reason or the platform is unsupported. Fail closed: NO
	// signal and NO prune (the entry may still refer to a live worker).
	VerdictUncertain
	// VerdictGone: the recorded process is DEFINITIVELY gone — the probe returned
	// procidentity.ErrProcessGone (kill(pid,0)==ESRCH), a positive negative rather
	// than an unreadable/transient failure. No signal (nothing to signal); the
	// caller may prune the stale entry. Kept distinct from VerdictUncertain so a
	// transient read error can never authorize a prune.
	VerdictGone
)

func (v Verdict) String() string {
	switch v {
	case VerdictMatch:
		return "match"
	case VerdictMismatch:
		return "mismatch"
	case VerdictUncertain:
		return "uncertain"
	case VerdictGone:
		return "gone"
	default:
		return "unknown"
	}
}

// wantIdentity is the recorded fingerprint this entry must match: the start time
// and executable path stamped at spawn time (by `weft worker start`, which reads
// them from the same procidentity probe used here).
func (e Entry) wantIdentity() procidentity.Identity {
	return procidentity.Identity{StartedAt: e.StartedAt, Exe: e.Exe}
}

// classify maps a procidentity probe result to a stop Verdict, fail closed. A
// probe error that is the definitive procidentity.ErrProcessGone sentinel
// (kill(pid,0)==ESRCH) is VerdictGone — the entry is prunable. Every OTHER probe
// error (unreadable, permission-denied, transient, or unsupported platform) is
// VerdictUncertain — never a definitive "gone" — so a transient read failure can
// never delete a live worker's entry.
func (e Entry) classify(live procidentity.Identity, probeErr error) Verdict {
	if probeErr != nil {
		if errors.Is(probeErr, procidentity.ErrProcessGone) {
			return VerdictGone
		}
		return VerdictUncertain
	}
	if e.wantIdentity().Matches(live) {
		return VerdictMatch
	}
	return VerdictMismatch
}

// VerifyLive probes the live process for e.PID via procidentity and classifies it.
// Used by the non-pidfd fallback signal path (the pidfd path in terminate_linux.go
// probes under a pinned handle and calls classify directly).
func (e Entry) VerifyLive() Verdict {
	live, err := procidentity.Probe(e.PID)
	return e.classify(live, err)
}
