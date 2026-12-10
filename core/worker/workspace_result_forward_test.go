//go:build unix

package worker

import (
	"context"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
)

type resultForwardProbe struct{ calls int }

func (p *resultForwardProbe) ReconcileWorkspaceResult(context.Context, *executor.Workspace, executor.LeaseRef) error {
	p.calls++
	return nil
}
func TestGuardProvisionerResultReconciliation(t *testing.T) {
	h, _ := newIsolationGrant(t, time.Second, false)
	for _, managed := range []bool{false, true} {
		var raw executor.Provisioner = &wfMockProvisioner{rootDir: t.TempDir()}
		if managed {
			raw = newGuardContractManagedProvider(t)
		}
		for _, present := range []bool{false, true} {
			probe := &resultForwardProbe{}
			provider := raw
			if present {
				provider = executor.PreserveWorkspaceResultReconciler(raw, probe)
			}
			config := RunOnceConfig{Reporter: &trustBackend{}}
			deps, err := bindRunReporting(config, h, provider, 1, "observational")
			if err != nil {
				t.Fatal(err)
			}
			reconciler, ok := deps.provisioner.(executor.WorkspaceResultReconciler)
			if ok != present {
				t.Fatalf("managed=%v presence=%v became %v", managed, present, ok)
			}
			if ok {
				if err := reconciler.ReconcileWorkspaceResult(h.Context(), nil, h.binding.Lease); err != nil {
					t.Fatal(err)
				}
				if probe.calls != 1 {
					t.Fatal("production wrappers lost reconciliation")
				}
			}
		}
	}
}
