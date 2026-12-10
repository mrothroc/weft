package cli

// Pure-stdlib helpers retained after an earlier pluginproxy migration. They
// are referenced from test files that run before / outside the plugin proxy
// dispatch.

import (
	"os"
	"strconv"
	"strings"
)

// normalizeCLITrainLabel returns the canonical "train:" prefixed form of a
// label, or "" if the input is blank. Idempotent: an already-prefixed label
// is returned unchanged.
func normalizeCLITrainLabel(label string) string {
	label = strings.TrimSpace(label)
	if label == "" {
		return ""
	}
	if strings.HasPrefix(label, "train:") {
		return label
	}
	return "train:" + label
}

// reviewTrainConcurrencyFromEnv reads the WEFT_REVIEW_TRAIN_CONCURRENCY
// environment variable. Returns the parsed int when set + parseable;
// returns the provided fallback otherwise.
func reviewTrainConcurrencyFromEnv(fallback int) int {
	raw := strings.TrimSpace(os.Getenv("WEFT_REVIEW_TRAIN_CONCURRENCY"))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return n
}

// clampReviewTrainConcurrency bounds n to [1, 10]. Used by the review-train
// CLI to ensure the worker pool is non-empty and not unbounded.
func clampReviewTrainConcurrency(n int) int {
	if n < 1 {
		return 1
	}
	if n > 10 {
		return 10
	}
	return n
}
