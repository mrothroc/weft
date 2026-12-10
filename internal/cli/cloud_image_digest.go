package cli

import "os"

// CloudImageDigestFromEnv returns the container image digest for the current
// Cloud Run Job execution. It reads IMAGE_DIGEST first (the canonical neutral
// variable), then falls back to K_REVISION (the Cloud Run-specific revision
// identifier). Returns empty string if neither is set.
//
// This helper belongs in the remote-worker adapter (internal/cli) rather than
// in core/executor because K_REVISION is a GCP Cloud Run env var — provider-
// specific vocabulary that must not appear in provider-neutral core packages.
// core/executor.ImageDigestFromEnv reads only IMAGE_DIGEST.
func CloudImageDigestFromEnv() string {
	if v := os.Getenv("IMAGE_DIGEST"); v != "" {
		return v
	}
	return os.Getenv("K_REVISION")
}
