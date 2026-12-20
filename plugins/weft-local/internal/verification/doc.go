// Package verification owns SDLC acceptance-criteria parsing and verification
// execution for the weft-local plugin. It was relocated from the host
// internal/executor/verify package in R3 A7 so the host executor stays
// SDLC-agnostic.
//
// Post-A7 convergence status (R3 W7 adjudication):
//
//   - Acceptance-criteria PARSING is single-owned here. The acceptance
//     gate's free-text parsing (ExtractACFilePaths, HasBehavioralPhrase)
//     was moved into acparse.go; internal/gates/acceptance delegates via
//     thin wrappers, and the go-command grammar shared by
//     ParseAcceptanceCriteria and ParseSteps is built from the single
//     goCommandGrammar fragment (parser.go).
//   - runtimegates.VerificationGateRunner does NOT run this package's
//     check engine, and that is deliberate: its gate is
//     internal/gates/verification.BuildTestGate, whose execution POLICY
//     is behaviorally distinct from Runner (adaptive 5–20m scaled
//     timeouts vs the flat 2m DefaultTimeout; classified
//     environment/code review findings vs pass/fail Evidence;
//     combined/truncated output classification vs raw capture; and a
//     different timeout-vs-exit-code precedence on failure). Those
//     behaviors are preserved per-caller and must not be merged.
//
// The two callers share ExecResult. Behavioral checks use RunCommand.
// BuildTestGate uses execproc for observed launches and group cancellation,
// with its own command environment and cache placement.
package verification
