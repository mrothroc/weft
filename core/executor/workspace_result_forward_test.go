package executor

import (
	"context"
	"testing"
)

type resultForwardProbe struct{ calls int }

func (p *resultForwardProbe) ReconcileWorkspaceResult(context.Context, *Workspace, LeaseRef) error {
	p.calls++
	return nil
}
func TestSinkProvisionerResultReconciliation(t *testing.T) {
	base := &capabilityProvisioner{root: t.TempDir()}
	for _, managed := range []bool{false, true} {
		var raw Provisioner = base
		if managed {
			raw = &managedCapability{Provisioner: base, TeardownVerifier: verificationCapability{}, WorkspaceDispositionRecorder: &dispositionCapability{}, WorkspaceRenewalRecorder: renewalCapability{}}
		}
		for _, present := range []bool{false, true} {
			probe := &resultForwardProbe{}
			provider := raw
			if present {
				provider = PreserveWorkspaceResultReconciler(raw, probe)
			}
			session, err := NewRunEventSession(eventTestBinding(), &eventTestSink{}, 1)
			if err != nil {
				t.Fatal(err)
			}
			wrapped := NewSinkProvisioner(session, provider)
			reconciler, ok := wrapped.(WorkspaceResultReconciler)
			if ok != present {
				t.Fatalf("managed=%v presence=%v became %v", managed, present, ok)
			}
			if ok {
				if err := reconciler.ReconcileWorkspaceResult(t.Context(), nil, LeaseRef{}); err != nil {
					t.Fatal(err)
				}
				if probe.calls != 1 {
					t.Fatal("physical readiness not forwarded")
				}
			}
			_, d := wrapped.(WorkspaceDispositionRecorder)
			_, v := wrapped.(TeardownVerifier)
			_, n := wrapped.(WorkspaceRenewalRecorder)
			_, m := wrapped.(LeaseWorkspaceProvisioner)
			if d != managed || v != managed || n != managed || m != managed {
				t.Fatal("forwarding changed other optional capabilities")
			}
		}
	}
}
