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

// testBudget returns the effective test deadline used for both the candidate
// command and its base rerun: the explicit policy budget, otherwise the
// wildcard budget for ./... or the adaptive budget for selected packages.
func testBudget(policy Policy, fullSuite bool, pkgCount int) time.Duration {
	if policy.TestTimeout > 0 {
		return policy.TestTimeout
	}
	if fullSuite {
		return wildcardTimeout()
	}
	return scaleTimeout(pkgCount)
}

// goTestCommandWithBudget pairs the effective budget with the go test command
// built from it, so callers that must keep candidate and base reruns on the
// same deadline rules cannot apply the budget to only one side.
func goTestCommandWithBudget(policy Policy, pkgs []string, fullSuite bool) (string, []string, time.Duration) {
	timeout := testBudget(policy, fullSuite, len(pkgs))
	name, args := goTestCommand(policy.GoTest, pkgs, timeout)
	return name, args, timeout
}

// goTestTimeoutMargin returns how far go test's per-binary limit must sit
// below the gate's own deadline: min(1m, budget/10), so the gate always
// remains authoritative while sub-minute budgets still leave a positive limit.
func goTestTimeoutMargin(budget time.Duration) time.Duration {
	margin := budget / 10
	if margin > time.Minute {
		margin = time.Minute
	}
	return margin
}

// goTestPerBinaryTimeout keeps go test's per-binary limit strictly below the
// gate's own deadline by applying goTestTimeoutMargin.
func goTestPerBinaryTimeout(budget time.Duration) time.Duration {
	if budget <= 0 {
		return 0
	}
	return budget - goTestTimeoutMargin(budget)
}

// isFullSuiteSentinel reports whether changedGoPackages signalled that
// the caller should run `go test ./...` rather than a per-package list.
// The sentinel value is the single-element slice `[]string{"./..."}`,
// returned by changedGoPackages when go.mod or go.sum is in the diff.
// Defining the predicate as a named helper keeps the meaning obvious at
// the Check call site and gives wildcardTimeout an unambiguous trigger.
func isFullSuiteSentinel(pkgs []string) bool {
	return len(pkgs) == 1 && pkgs[0] == "./..."
}
