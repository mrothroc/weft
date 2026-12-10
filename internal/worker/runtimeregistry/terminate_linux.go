//go:build linux

package runtimeregistry

import (
	"errors"
	"fmt"

	"golang.org/x/sys/unix"
	"wefthq.dev/weft/internal/procidentity"
)

// SignalTermStable delivers SIGTERM to the process recorded by entry in a
// PID-reuse-safe way using a pidfd, which pins the exact process INSTANCE rather
// than whatever currently holds the PID.
//
// Ordering matters: it opens the pidfd FIRST, then probes identity via
// procidentity (the SAME probe `weft worker list` uses) and classifies, then sends
// via the pidfd. If the pinned process exits between the probe and the send,
// PidfdSendSignal returns ESRCH — so a recycled PID's new owner is never signalled,
// closing the classic probe->kill TOCTOU on Linux.
//
// Returns (verdict, delivered, err). delivered is true only when a SIGTERM was
// actually sent. ErrUnsupportedPlatform means the caller should fall back to
// verify-then-kill-by-PID (pidfd unavailable on this kernel).
func SignalTermStable(entry Entry) (Verdict, bool, error) {
	fd, err := unix.PidfdOpen(entry.PID, 0)
	if err != nil {
		switch {
		case errors.Is(err, unix.ENOSYS):
			// pidfd_open unavailable (kernel < 5.3): fall back to kill-by-PID.
			return VerdictUncertain, false, ErrUnsupportedPlatform
		case errors.Is(err, unix.ESRCH):
			// pidfd_open(2) documents ESRCH as "the process does not exist" — a
			// DEFINITIVE gone. Nothing to signal; report VerdictGone so the caller
			// prunes the stale entry. This is a positive "not found", distinct from
			// the transient/unsupported paths above which stay Uncertain (no prune).
			return VerdictGone, false, nil
		case errors.Is(err, unix.ENOENT):
			// ENOENT is NOT a documented pidfd_open "process gone" error, so do not
			// treat it as a definitive gone that would authorize a prune. Fail closed
			// to Uncertain rather than risk pruning a live worker on an unexpected
			// kernel/seccomp/runtime path that surfaced ENOENT.
			return VerdictUncertain, false, nil
		default:
			return VerdictUncertain, false, fmt.Errorf("runtimeregistry: pidfd_open pid %d: %w", entry.PID, err)
		}
	}
	defer func() { _ = unix.Close(fd) }()

	live, perr := procidentity.Probe(entry.PID)
	verdict := entry.classify(live, perr)
	if verdict != VerdictMatch {
		return verdict, false, nil
	}

	if err := unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0); err != nil {
		switch {
		case errors.Is(err, unix.ENOSYS):
			// pidfd_send_signal unavailable (kernel 5.1–5.2): fall back.
			return VerdictUncertain, false, ErrUnsupportedPlatform
		case errors.Is(err, unix.ESRCH):
			// The pinned instance exited after we verified it — nothing to signal,
			// and no recycled PID holder was touched. Fail closed.
			return VerdictUncertain, false, nil
		default:
			return VerdictMatch, false, fmt.Errorf("runtimeregistry: pidfd_send_signal pid %d: %w", entry.PID, err)
		}
	}
	return VerdictMatch, true, nil
}
