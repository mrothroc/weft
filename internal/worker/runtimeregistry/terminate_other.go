//go:build !linux

package runtimeregistry

// SignalTermStable has no reuse-stable process handle on this platform (e.g. darwin
// lacks pidfd), so it reports ErrUnsupportedPlatform. Callers fall back to
// verify-then-kill-by-PID, which defeats the target threat (a PID reused BEFORE the
// stop runs) via the identity probe; the residual same-instant probe->kill window is
// documented as an accepted, deferred hardening.
func SignalTermStable(_ Entry) (Verdict, bool, error) {
	return VerdictUncertain, false, ErrUnsupportedPlatform
}
