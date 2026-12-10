package executor

import (
	"context"
	"fmt"
	"testing"
	"time"
	"wefthq.dev/weft/core/gate"
)

type capabilityProvisioner struct {
	root     string
	cleanups int
}

func (p *capabilityProvisioner) Provision(context.Context, ProvisionOpts) (*Workspace, error) {
	return &Workspace{RootDir: p.root}, nil
}
func (p *capabilityProvisioner) Cleanup(context.Context, *Workspace) error { p.cleanups++; return nil }

type dispositionCapability struct {
	err   error
	calls int
}

func (p *dispositionCapability) RecordWorkspaceDisposition(context.Context, *Workspace, string) error {
	p.calls++
	return p.err
}

type verificationCapability struct{}

func (verificationCapability) VerifiesTeardown() {}

type renewalCapability struct{}

func (renewalCapability) RecordWorkspaceRenewal(context.Context, *Workspace, LeaseRef, time.Time) error {
	return nil
}

type managedCapability struct {
	Provisioner
	TeardownVerifier
	WorkspaceDispositionRecorder
	WorkspaceRenewalRecorder
	scopes int
}

func (p *managedCapability) ScopeManagedLease(LeaseRef, time.Duration, time.Time) (LeaseWorkspaceProvisioner, error) {
	p.scopes++
	return p, nil
}

func TestSinkProvisionerOptionalCapabilities(t *testing.T) {
	base := &capabilityProvisioner{root: t.TempDir()}
	d := &dispositionCapability{}
	v := verificationCapability{}
	n := renewalCapability{}
	cases := []Provisioner{
		base,
		struct {
			Provisioner
			WorkspaceDispositionRecorder
		}{base, d},
		struct {
			Provisioner
			TeardownVerifier
		}{base, v},
		struct {
			Provisioner
			WorkspaceDispositionRecorder
			TeardownVerifier
		}{base, d, v},
		struct {
			Provisioner
			WorkspaceRenewalRecorder
		}{base, n},
		struct {
			Provisioner
			WorkspaceDispositionRecorder
			WorkspaceRenewalRecorder
		}{base, d, n},
		struct {
			Provisioner
			TeardownVerifier
			WorkspaceRenewalRecorder
		}{base, v, n},
		struct {
			Provisioner
			WorkspaceDispositionRecorder
			TeardownVerifier
			WorkspaceRenewalRecorder
		}{base, d, v, n},
		&managedCapability{Provisioner: base, TeardownVerifier: v, WorkspaceDispositionRecorder: d, WorkspaceRenewalRecorder: n},
	}
	for index, raw := range cases {
		t.Run(fmt.Sprint(index), func(t *testing.T) {
			session, err := NewRunEventSession(eventTestBinding(), &eventTestSink{}, 1)
			if err != nil {
				t.Fatal(err)
			}
			projected := NewSinkProvisioner(session, raw)
			_, rd := raw.(WorkspaceDispositionRecorder)
			_, pd := projected.(WorkspaceDispositionRecorder)
			_, rv := raw.(TeardownVerifier)
			_, pv := projected.(TeardownVerifier)
			_, rn := raw.(WorkspaceRenewalRecorder)
			_, pn := projected.(WorkspaceRenewalRecorder)
			_, rm := raw.(LeaseWorkspaceProvisioner)
			pm, m := projected.(LeaseWorkspaceProvisioner)
			if rd != pd || rv != pv || rn != pn || rm != m {
				t.Fatalf("optional capabilities changed: raw=%v/%v/%v/%v projected=%v/%v/%v/%v", rd, rv, rn, rm, pd, pv, pn, m)
			}
			if m {
				scoped, err := pm.ScopeManagedLease(eventTestBinding().Lease, time.Second, time.Now())
				if err != nil || scoped == nil || raw.(*managedCapability).scopes != 1 {
					t.Fatalf("managed scoping not forwarded: %v", err)
				}
			}
		})
	}
}
func TestSinkProvisionerRuntimeManagedDetection(t *testing.T) {
	base := &capabilityProvisioner{root: t.TempDir()}
	raw := &managedCapability{Provisioner: base, TeardownVerifier: verificationCapability{}, WorkspaceDispositionRecorder: &dispositionCapability{}, WorkspaceRenewalRecorder: renewalCapability{}}
	session, err := NewRunEventSession(eventTestBinding(), &eventTestSink{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	engine := &flatProbeEngine{run: func(*Workspace, int) (gate.StageOutput, error) { return gate.StageOutput{}, context.Canceled }}
	source := &flatProbeSource{}
	runtime := NewRunnerRuntime(TaskLease{}, NewSinkProvisioner(session, raw), engine, flatProbeGates{run: flatProbeAccept}, source)
	err = runtime.Run(t.Context())
	if engine.calls != 0 || err == nil {
		t.Fatalf("wrapped managed provisioner bypassed readiness: engine=%d err=%v", engine.calls, err)
	}
}
