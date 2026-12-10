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
// Exec-mechanics convergence:
//
//   - The shared, behavior-neutral command-exec MECHANICS — building the
//     per-command timeout context, constructing exec.CommandContext,
//     setting cmd.Dir, capturing stdout/stderr into separate buffers, and
//     measuring wall-clock duration — are now single-owned by RunCommand
//     in exec_core.go. Both Runner.runBehavioralCheck (here) and
//     internal/gates/verification.BuildTestGate's runCommand consume it.
//   - RunCommand returns the neutral ExecResult (raw stdout/stderr,
//     duration, the unmodified cmd.Run() error, and a DeadlineExceeded
//     flag) WITHOUT imposing pass/fail, classification, or error
//     precedence. Each caller keeps its own per-caller timeout source and
//     its own branch ordering over those raw signals, so the distinct
//     behaviors above are preserved exactly. Only the duplicated
//     mechanics were converged — never the policy.
package verification
