//go:build darwin || linux

package workerhardening

import "testing"

func TestWorkerHardeningCapstone(t *testing.T) {
	defer hardeningCost(t)()
	assertHardeningInfrastructure(t)
	if !t.Run("ContainerInput", hardeningContainerInputControls) {
		return
	}
	if !t.Run("CompanionFailureDiagnostics", hardeningCompanionFailureDiagnostics) {
		return
	}
	// Parent-owned artifacts survive every arm. Acquire lazily so a focused
	// input-control run neither builds nor launches native companions.
	source, outputs := t.TempDir(), t.TempDir()
	var cached hardeningBinaries
	built, ready := false, false
	binaries := func(current *testing.T) hardeningBinaries {
		if !built {
			built = true // A refused acquisition is never retried by another arm.
			cached = buildHardeningBinaries(current, source, outputs, false)
			ready = true
		}
		if !ready {
			current.Fatal("shared artifact acquisition failed; no retry")
		}
		return cached
	}
	t.Run("Base", func(t *testing.T) {
		defer hardeningCost(t)()
		t.Run("Acquisition", func(t *testing.T) {
			defer hardeningCost(t)()
			f := newHardeningScenario(t, binaries(t), 9)
			var receipt hardeningReceipt
			t.Run("Composed", func(t *testing.T) {
				defer hardeningPhase(t, "scenario")()
				receipt = runHardeningCompanion(t, binaries(t), binaries(t).provider, "TestWorkerHardeningProviderCompanion", "Base/Acquisition", f.root)
			})
			if t.Failed() {
				return
			}
			t.Run("Assembled", func(t *testing.T) {
				defer hardeningPhase(t, "assembled")()
				assertHardeningAssembled(t, binaries(t), f, receipt)
			})
		})
		t.Run("RenewalClock", func(t *testing.T) { hardeningRenewalArm(t, binaries(t), "Base/RenewalClock") })
	})
	t.Run("A", func(t *testing.T) {
		t.Run("Start", func(t *testing.T) { hardeningStartArm(t, binaries(t)) })
	})
	t.Run("B", func(t *testing.T) {
		defer hardeningCost(t)()
		for _, winner := range []string{"census", "release"} {
			t.Run(winner, func(t *testing.T) { hardeningRecoveryArm(t, binaries(t), winner) })
		}
	})
	t.Run("C", func(t *testing.T) {
		defer hardeningCost(t)()
		for _, runner := range []string{"Workflow", "Flat"} {
			t.Run(runner, func(t *testing.T) { hardeningResultArm(t, binaries(t), runner) })
		}
	})
	t.Run("D", func(t *testing.T) {
		defer hardeningCost(t)()
		for _, order := range []string{"after", "before"} {
			t.Run(order, func(t *testing.T) { hardeningOutcomeArm(t, binaries(t), order) })
		}
	})
	t.Run("G", func(t *testing.T) { hardeningCapacityArm(t, binaries(t)) })
}
