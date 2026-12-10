//go:build darwin || linux

package workerhardening

import (
	"testing"

	"wefthq.dev/weft/core/testutil/fixturephase"
)

// The shared scenario tasks are leased for the renewal companion's whole
// multi-lease window and then run the arm's own checks. Their execution timeout
// must keep the full work budget beyond that window, however long the fixture
// lease becomes.
func TestWorkerHardeningRecoveryTimeoutCoversLeaseWindow(t *testing.T) {
	got := hardeningScenarioBootConfig().ExecutionTimeout
	if fixturephase.RenewalWindow < 2*fixturephase.LeaseTTL {
		t.Fatalf("renewal window %s does not outlive two fixture leases (%s)", fixturephase.RenewalWindow, fixturephase.LeaseTTL)
	}
	if got-fixturephase.RenewalWindow < fixturephase.ScenarioWorkBudget {
		t.Fatalf("scenario execution timeout %s leaves %s beyond the %s renewal window, want at least %s", got, got-fixturephase.RenewalWindow, fixturephase.RenewalWindow, fixturephase.ScenarioWorkBudget)
	}
}
