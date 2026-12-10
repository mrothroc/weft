// Package executortest contains shared test-only helpers for executor
// packages.
//
// The timeout helper is intentionally scoped to positive-path subprocess tests:
// it adds headroom for machine-level CPU contention without changing product
// behavior. Negative-path tests that assert timeout behavior should keep their
// deliberately small fixed budgets.
package executortest

import (
	"os"
	"strconv"
	"time"
)

const (
	baseTimeout    = 5 * time.Second
	defaultScale   = 4.0
	maxTestTimeout = 20 * time.Second
)

// Timeout returns a CPU-contention-tolerant positive-path subprocess deadline.
//
// This is a TEST ARTIFACT deadline, not product behavior. It starts from the
// historical 5s base, applies WEFT_TEST_TIMEOUT_SCALE headroom, and caps the
// result at 20s so a truly hung mock subprocess still fails promptly. Invalid,
// empty, zero, or negative scale values fall back to the default scale.
func Timeout() time.Duration {
	scale := defaultScale
	if raw := os.Getenv("WEFT_TEST_TIMEOUT_SCALE"); raw != "" {
		if parsed, err := strconv.ParseFloat(raw, 64); err == nil && parsed > 0 {
			scale = parsed
		}
	}

	timeout := time.Duration(float64(baseTimeout) * scale)
	if timeout > maxTestTimeout {
		return maxTestTimeout
	}
	return timeout
}
