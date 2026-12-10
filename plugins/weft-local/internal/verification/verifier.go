package verification

import (
	"context"
	"fmt"
)

// Verifier parses SDLC acceptance criteria and runs verification checks.
type Verifier struct {
	runner  *Runner
	workDir string
}

// NewVerifier creates a Verifier.
func NewVerifier(runner *Runner, workDir string) *Verifier {
	return &Verifier{runner: runner, workDir: workDir}
}

// Verify parses acceptance criteria and runs all verification checks.
func (v *Verifier) Verify(ctx context.Context, ac string, workDir string) (*VerificationResult, error) {
	if ac == "" {
		return nil, nil
	}

	dir := workDir
	if dir == "" {
		dir = v.workDir
	}

	parsed, err := ParseAcceptanceCriteria(ac)
	if err != nil {
		return nil, fmt.Errorf("parsing acceptance criteria: %w", err)
	}

	return v.runner.RunAll(ctx, parsed, dir)
}
