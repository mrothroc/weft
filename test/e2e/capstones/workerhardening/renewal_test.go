//go:build darwin || linux

package workerhardening

import "testing"

func hardeningRenewalArm(t *testing.T, b hardeningBinaries, arm string) {
	defer hardeningCost(t)()
	f := newHardeningScenario(t, b, 8)
	var receipt hardeningReceipt
	t.Run("Composed", func(t *testing.T) {
		defer hardeningPhase(t, "scenario")()

		receipt = runHardeningCompanion(t, b, b.core, "TestWorkerHardeningRenewalCompanion", arm, f.root)
	})
	if t.Failed() {
		return
	}
	t.Run("Assembled", func(t *testing.T) {
		defer hardeningPhase(t, "assembled")()
		assertHardeningAssembled(t, b, f, receipt)
	})
}
