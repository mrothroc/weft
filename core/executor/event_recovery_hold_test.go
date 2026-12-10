package executor

import (
	"context"
	"errors"
	"os"
	"testing"
)

type holdFailureProvisioner struct {
	root     string
	cleanups int
}

func (p *holdFailureProvisioner) Provision(context.Context, ProvisionOpts) (*Workspace, error) {
	return &Workspace{RootDir: p.root}, nil
}
func (p *holdFailureProvisioner) Cleanup(context.Context, *Workspace) error { p.cleanups++; return nil }

type holdFailureRecorder struct {
	err   error
	calls int
}

func (p *holdFailureRecorder) RecordWorkspaceDisposition(context.Context, *Workspace, string) error {
	p.calls++
	return p.err
}

func TestRecoveryHoldDeliveryFailureRetainsWorkspace(t *testing.T) {
	cause := errors.New("physical hold record refused")
	base := &holdFailureProvisioner{root: t.TempDir()}
	recorder := &holdFailureRecorder{err: cause}
	raw := struct {
		Provisioner
		WorkspaceDispositionRecorder
	}{base, recorder}
	binding := eventTestBinding()
	session, err := NewRunEventSession(binding, NewLegacyEventSink(binding, LegacyEventPorts{Provisioner: raw}), 1)
	if err != nil {
		t.Fatal(err)
	}
	projected := NewSinkProvisioner(session, raw)
	ws := &Workspace{RootDir: base.root}
	recovery := NewWorkspaceRecoveryState(false)
	err = recovery.Hold(t.Context(), projected, ws)
	var recoveryErr *GateEvaluationRecoveryError
	var deliveryErr *SinkDeliveryError
	if !errors.As(err, &recoveryErr) || !errors.As(err, &deliveryErr) || !errors.Is(err, cause) {
		t.Fatalf("hold failure lost original recovery cause: %v", err)
	}
	if deliveryErr.Durability != "required" || session.CheckWorkflowEffects() == nil {
		t.Errorf("failed recovery hold did not fail closed: durability=%q effects=%v", deliveryErr.Durability, session.CheckWorkflowEffects())
	}
	recovery.TerminalConfirmed()
	allowed, cleanupErr := recovery.PrepareCleanup(t.Context(), projected, ws)
	if allowed {
		_ = projected.Cleanup(t.Context(), ws)
	}
	if allowed || cleanupErr == nil || base.cleanups != 0 {
		t.Fatalf("failed hold permitted cleanup: allowed=%v cleanup=%d err=%v", allowed, base.cleanups, cleanupErr)
	}
	if _, err := os.Stat(base.root); err != nil {
		t.Fatalf("workspace not retained: %v", err)
	}
	if recorder.calls != 2 {
		t.Fatalf("physical hold failures not surfaced: calls=%d", recorder.calls)
	}
}
