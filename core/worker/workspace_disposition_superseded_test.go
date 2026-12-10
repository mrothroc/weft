package worker

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

// failingRenewalRecorder refuses every physical renewal write with one error.
type failingRenewalRecorder struct {
	executor.LeaseWorkspaceProvisioner
	err error
}

func (p *failingRenewalRecorder) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, anchor)
	if err != nil {
		return nil, err
	}
	p.LeaseWorkspaceProvisioner = scoped
	return p, nil
}

func (p *failingRenewalRecorder) RecordWorkspaceRenewal(context.Context, *executor.Workspace, executor.LeaseRef, time.Time) error {
	return p.err
}

func provisionForDisposition(t *testing.T, h *LeaseHandle, provider executor.Provisioner) (*leaseWorkspaceProvisioner, *executor.Workspace) {
	t.Helper()
	scoped, p := scopeRunWorkspace(provider, h)
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOpts{RunID: h.binding.Run.RunID, TaskID: h.binding.TaskID, Lease: h.binding.Lease})
	if err != nil {
		t.Fatal(err)
	}
	return p, ws
}

// A renewal reply whose record is attempted while the handle is settling is
// refused by ordinary admission. Once the terminal is confirmed that refusal is
// superseded evidence, not a failed write, and must not fail the disposition.
func TestWorkspaceDispositionIgnoresSupersededRenewalAfterTerminal(t *testing.T) {
	h, r := newIsolationGrant(t, time.Hour, false)
	provider := &isolationManagedRecorder{LeaseWorkspaceProvisioner: newGuardContractManagedProvider(t), handle: h, raw: r, persisted: make(chan time.Time, 16), positive: make(chan string, 2)}
	p, ws := provisionForDisposition(t, h, provider)
	if err := h.BeginSettling(); err != nil {
		t.Fatal(err)
	}
	// The reply lands in the settling window: its record is queued before the
	// subscription closes, so closing drains it through the refusing sink.
	if err := p.observer.record(LeaseRenewal{Lease: h.binding.Lease, ServerTime: time.Now().UTC().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := h.ConfirmTerminal(); err != nil {
		t.Fatal(err)
	}
	if err := p.RecordWorkspaceDisposition(context.Background(), ws, executor.WorktreeCleanupReady); err != nil {
		t.Fatalf("disposition after a confirmed terminal failed on superseded renewal evidence: %v", err)
	}
	if attempted, _, _, _, _, state := p.observer.status(h.binding.Lease); !attempted || state != "failed" {
		t.Fatalf("the settling-window record was not attempted and refused: attempted=%v state=%s", attempted, state)
	}
}

// Without a confirmed terminal the same refusal is not superseded: nothing has
// proven the run finished, so the disposition still fails closed.
func TestWorkspaceDispositionKeepsSettlingRefusalWithoutConfirmedTerminal(t *testing.T) {
	h, r := newIsolationGrant(t, time.Hour, false)
	provider := &isolationManagedRecorder{LeaseWorkspaceProvisioner: newGuardContractManagedProvider(t), handle: h, raw: r, persisted: make(chan time.Time, 16), positive: make(chan string, 2)}
	p, ws := provisionForDisposition(t, h, provider)
	if err := h.BeginSettling(); err != nil {
		t.Fatal(err)
	}
	if err := p.observer.record(LeaseRenewal{Lease: h.binding.Lease, ServerTime: time.Now().UTC().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := p.RecordWorkspaceDisposition(context.Background(), ws, executor.WorktreeRecoveryUnsettled); !errors.Is(err, errLeaseSettling) {
		t.Fatalf("disposition without a confirmed terminal = %v, want the settling refusal", err)
	}
}

// Negative control: a physical renewal write that failed before the terminal is
// a real error. A confirmed terminal does not excuse it.
func TestWorkspaceDispositionKeepsRealRenewalWriteFailureAfterTerminal(t *testing.T) {
	h, _ := newIsolationGrant(t, time.Hour, false)
	cause := errors.New("renewal record write failed")
	provider := &failingRenewalRecorder{LeaseWorkspaceProvisioner: newGuardContractManagedProvider(t), err: cause}
	p, ws := provisionForDisposition(t, h, provider)
	if err := p.observer.record(LeaseRenewal{Lease: h.binding.Lease, ServerTime: time.Now().UTC().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	// Closing drains the queued record through the failing writer while the
	// handle is still active, so the stored error is the write failure.
	if err := p.closeObservation(); !errors.Is(err, cause) {
		t.Fatalf("closeObservation = %v, want the renewal write failure", err)
	}
	if err := h.BeginSettling(); err != nil {
		t.Fatal(err)
	}
	if err := h.ConfirmTerminal(); err != nil {
		t.Fatal(err)
	}
	if err := p.RecordWorkspaceDisposition(context.Background(), ws, executor.WorktreeCleanupReady); !errors.Is(err, cause) {
		t.Fatalf("disposition after a real renewal write failure = %v, want that failure", err)
	}
}

func TestOnlySettlementRefusals(t *testing.T) {
	other := errors.New("renewal record write failed")
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"nil":               {nil, false},
		"settling":          {errLeaseSettling, true},
		"retired":           {errLeaseRetired, true},
		"joined refusals":   {errors.Join(errLeaseSettling, errLeaseRetired), true},
		"nested join":       {errors.Join(errors.Join(errLeaseSettling)), true},
		"other":             {other, false},
		"refusal and other": {errors.Join(errLeaseSettling, other), false},
		"wrapped refusal":   {fmt.Errorf("record: %w", errLeaseSettling), false},
		"lease lost":        {executor.ErrLeaseLost, false},
	} {
		if got := onlySettlementRefusals(tc.err); got != tc.want {
			t.Errorf("%s: onlySettlementRefusals = %v, want %v", name, got, tc.want)
		}
	}
}

// A refusal joined with any other observation failure is not superseded, and
// nothing is superseded without the finalizer's confirmed terminal.
func TestSupersededByTerminalKeepsEverythingButLoneRefusals(t *testing.T) {
	cause := errors.New("workspace renewal observation drain unconfirmed")
	if err := supersededByTerminal(errors.Join(errLeaseSettling, cause), true); !errors.Is(err, cause) {
		t.Fatalf("joined real failure = %v, want it kept", err)
	}
	if err := supersededByTerminal(errors.Join(errLeaseSettling), false); !errors.Is(err, errLeaseSettling) {
		t.Fatalf("refusal without a confirmed terminal = %v, want it kept", err)
	}
	if err := supersededByTerminal(errors.Join(errLeaseSettling), true); err != nil {
		t.Fatalf("lone refusal after a confirmed terminal = %v, want nil", err)
	}
}

// Cleanup follows the cleanup-ready disposition and joins the same observation.
func TestWorkspaceCleanupIgnoresSupersededRenewalAfterTerminal(t *testing.T) {
	h, r := newIsolationGrant(t, time.Hour, false)
	provider := &isolationManagedRecorder{LeaseWorkspaceProvisioner: newGuardContractManagedProvider(t), handle: h, raw: r, persisted: make(chan time.Time, 16), positive: make(chan string, 2)}
	p, ws := provisionForDisposition(t, h, provider)
	if err := h.BeginSettling(); err != nil {
		t.Fatal(err)
	}
	if err := p.observer.record(LeaseRenewal{Lease: h.binding.Lease, ServerTime: time.Now().UTC().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if err := h.ConfirmTerminal(); err != nil {
		t.Fatal(err)
	}
	if err := p.Cleanup(context.Background(), ws); err != nil {
		t.Fatalf("cleanup after a confirmed terminal failed on superseded renewal evidence: %v", err)
	}
}
