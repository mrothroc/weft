package runtimegates

import (
	"context"

	verifygate "wefthq.dev/weft/plugins/weft-local/gates/verification"
)

// CheckLanding evaluates the repository commands at the coordinator's pinned base.
func (r *VerificationGateRunner) CheckLanding(ctx context.Context, base string, env []string, policy verifygate.Policy) (verifygate.Evaluation, error) {
	return (&verifygate.BuildTestGate{}).Evaluate(ctx, verifygate.VerificationInput{
		Root: r.projectRoot, BaseCommit: base, LandingEnv: env, LandingPolicy: &policy,
	})
}
