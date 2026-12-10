// Package execproc provides a domain-neutral subprocess runner.
//
// It handles spawning binaries, bounded stream capture, optional live tees,
// timeout and cancellation classification, and post-exit I/O drain limits.
// On Unix, timeout/cancel kills the child's entire process group so
// grandchildren cannot hold the output pipes open past the deadline.
// Observed launches add independent post-join drain evidence. ProcessEvidence.Owned
// is a residual roster plus the captured leader anchor, not a lifetime genealogy:
// only an accepted complete census proving absence retires a descendant.
// Roster membership alone never proves drain; identity anomalies stay fail-closed.
// Host-side executors consume this package as a shared process-running
// primitive. This package and its shared internal text helper depend only on
// the standard library and stay free of domain-specific vocabulary.
package execproc
