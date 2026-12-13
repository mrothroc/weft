package app

import (
	"context"
	"fmt"

	"wefthq.dev/weft/internal/process"
)

// landVerificationFallback selects the workflow bytes the verifier uses when the
// candidate tree carries no committed project workflow. It resolves through the
// same ProcessResolver dispatch uses, so the fallback and dispatch agree, and an
// unknown or invalid requested name fails closed instead of silently degrading.
func landVerificationFallback(ctx context.Context, projectRoot string, provider process.PatternProvider, requested string) (string, error) {
	name := requested
	switch name {
	case "", "true", "false":
		// Legacy boolean-as-string config values select the core default.
		name = ""
	}
	resolver, err := process.NewProcessResolver(ctx, projectRoot, provider)
	if err != nil {
		return "", fmt.Errorf("build land verification workflow resolver: %w", err)
	}
	rp, err := resolver.Resolve(name)
	if err != nil {
		return "", fmt.Errorf("resolve land verification workflow %q: %w", requested, err)
	}
	return string(rp.RawYAML), nil
}
