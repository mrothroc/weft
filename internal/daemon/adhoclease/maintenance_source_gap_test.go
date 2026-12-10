//go:build darwin || linux

package adhoclease_test

import (
	"testing"

	"errors"
	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	"wefthq.dev/weft/internal/daemon/maintenance/m0inventory"
)

// Enrollment eligibility and an admission-only inventory are not a process
// drain certificate. A launch gap can survive with neither an engine process
// nor a changed admission-owned row. The M0 owner must obtain native evidence.
func TestMaintenanceNativeCompositionRefusesUnprovenAdhocDrain(t *testing.T) {
	f := newFixture(t)
	eligibleBefore, err := adhoclease.EnrollmentEligible(t.Context(), f.config)
	if err != nil || eligibleBefore {
		t.Fatal("expected enrolled read-only classification", eligibleBefore, err)
	}
	source := admissionstore.New(f.config.Path)
	before, err := source.CaptureMaintenanceInventory(t.Context(), "source")
	if err != nil {
		t.Fatal(err)
	}
	_, beforeDigest, _, beforeClear := before.Facts()
	if !beforeClear {
		t.Fatal("initial journal prerequisite is not clear")
	}
	certified := false
	if err := m0inventory.WithQuiescence(t.Context(), f.config, "", func(string) error { certified = true; return nil }); err != nil || !certified {
		t.Fatal("proven initial drain did not certify", err)
	}
	grant := f.grant(t)
	ctx := executor.WithLeaseBinding(t.Context(), grant.Binding())
	observer := f.store.NewProcessObserver(grant)
	if err := observer.BeforeStart(ctx, "launch-gap"); err != nil {
		t.Fatal(err)
	}
	if err := observer.Finished(ctx, execproc.ProcessEvidence{Nonce: "launch-gap", Joined: true, Reason: "launch identity not observed"}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Fence(ctx, grant); err != nil {
		t.Fatal(err)
	}
	var phase string
	if err := f.db.QueryRow(`SELECT phase FROM adhoc_execution_drains WHERE execution_id='launch-gap'`).Scan(&phase); err != nil || phase != "unknown" {
		t.Fatal("genuine unproven hold missing", phase, err)
	}
	eligibleAfter, err := adhoclease.EnrollmentEligible(t.Context(), f.config)
	if err != nil || eligibleAfter != eligibleBefore {
		t.Fatal("existing enrollment observation unexpectedly changed", eligibleAfter, err)
	}
	after, err := source.CaptureMaintenanceInventory(t.Context(), "source")
	if err != nil {
		t.Fatal(err)
	}
	_, afterDigest, _, afterClear := after.Facts()
	if beforeDigest != afterDigest || !afterClear {
		t.Fatal("fixture no longer demonstrates the independent owner boundary", beforeDigest, afterDigest, afterClear)
	}
	certified = false
	err = m0inventory.WithQuiescence(t.Context(), f.config, "", func(string) error { certified = true; return nil })
	var refusal *m0inventory.SourceRefusal
	if certified || !errors.As(err, &refusal) || refusal.Kind != "maintenance_quiescence_unproven" {
		t.Fatal("native composition certified an unproven drain", certified, err)
	}
	if _, err := f.store.Acquire(ctx, f.request); err == nil {
		t.Fatal("unproven native hold did not actually block reacquisition")
	}
}
