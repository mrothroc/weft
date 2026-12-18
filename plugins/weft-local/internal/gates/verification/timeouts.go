package verification

import (
	"time"

	"wefthq.dev/weft/plugins/weft-local/internal/verificationbudget"
)

const commandTimeout = verificationbudget.Command

// largeDiffThreshold is the number of changed packages at which we fall back
// to `go test ./...` instead of listing individual packages, because Go can
// parallelize better with the wildcard pattern.
const largeDiffThreshold = 30

// maxTimeout caps the adaptive timeout to avoid unbounded waits.
const maxTimeout = verificationbudget.MaxTest

// scaleTimeout returns an adaptive timeout based on the number of packages:
// base (5m) + 1m per 5 packages, capped at 20m.
func scaleTimeout(pkgCount int) time.Duration {
	extra := time.Duration(pkgCount/5) * time.Minute
	timeout := commandTimeout + extra
	if timeout > maxTimeout {
		timeout = maxTimeout
	}
	return timeout
}

// wildcardTimeout returns the budget for a full-suite `go test ./...`
// invocation. Routed through a named helper so the two call sites
// (changedGoPackages err-fallback and the go.mod / large-diff full-suite
// path) stay in lockstep and the policy is easy to retune in one place.
// Previously the err-fallback used scaleTimeout(0) and the go.mod sentinel
// used scaleTimeout(len(testPkgs)) — both produced the 5m base, which is
// far too tight for a real full-suite run on a large project.
// wildcardTimeout returns maxTimeout (20m) so a dep bump that triggers
// ./... gets the same budget the large-diff path already used.
func wildcardTimeout() time.Duration { return maxTimeout }

// isFullSuiteSentinel reports whether changedGoPackages signalled that
// the caller should run `go test ./...` rather than a per-package list.
// The sentinel value is the single-element slice `[]string{"./..."}`,
// returned by changedGoPackages when go.mod or go.sum is in the diff.
// Defining the predicate as a named helper keeps the meaning obvious at
// the Check call site and gives wildcardTimeout an unambiguous trigger.
func isFullSuiteSentinel(pkgs []string) bool {
	return len(pkgs) == 1 && pkgs[0] == "./..."
}
