package adhoclease_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
)

type settlementRecordCounter struct {
	executor.LeaseWorkspaceProvisioner
	renewals, dispositions atomic.Int32
}

func (p *settlementRecordCounter) RecordWorkspaceRenewal(context.Context, *executor.Workspace, executor.LeaseRef, time.Time) error {
	p.renewals.Add(1)
	return nil
}
func (p *settlementRecordCounter) RecordWorkspaceDisposition(context.Context, *executor.Workspace, string) error {
	p.dispositions.Add(1)
	return nil
}
func TestWorkspaceSettledRenewalIsNoWrite(t *testing.T) {
	f := newFixture(t)
	g := f.grant(t)
	recorder := new(settlementRecordCounter)
	p := f.store.GuardWorkspace(g, recorder)
	ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
	ws := &executor.Workspace{RootDir: t.TempDir()}
	if err := p.RecordWorkspaceRenewal(ctx, ws, g.Run.Lease, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SubmitTerminal(ctx, g, operation(t, "complete")); err != nil {
		t.Fatal(err)
	}
	if err := p.RecordWorkspaceRenewal(ctx, ws, g.Run.Lease, time.Now()); err != nil {
		t.Fatalf("confirmed terminal made delayed observation a loss: %v", err)
	}
	if recorder.renewals.Load() != 1 {
		t.Fatal("settling admitted a physical renewal write")
	}
	if err := p.RecordWorkspaceDisposition(ctx, ws, executor.WorktreeCleanupReady); err != nil {
		t.Fatal(err)
	}
	if recorder.dispositions.Load() != 1 {
		t.Fatal("settling blocked authorized disposition")
	}
}
func TestWorkspaceSettledEvidenceStillFenced(t *testing.T) {
	for _, kind := range []string{"revoked", "expired"} {
		t.Run(kind, func(t *testing.T) {
			f := newFixture(t)
			g := f.grant(t)
			recorder := new(settlementRecordCounter)
			p := f.store.GuardWorkspace(g, recorder)
			ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
			ws := &executor.Workspace{RootDir: t.TempDir()}
			if err := f.store.SubmitTerminal(ctx, g, operation(t, "complete")); err != nil {
				t.Fatal(err)
			}
			if kind == "revoked" {
				if err := f.store.Fence(ctx, g); err != nil {
					t.Fatal(err)
				}
			} else {
				f.clock.Add(int64(g.TTL))
			}
			if err := p.RecordWorkspaceRenewal(ctx, ws, g.Run.Lease, time.Now()); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("late observation ignored real fence/expiry: %v", err)
			}
			if err := p.RecordWorkspaceDisposition(ctx, ws, executor.WorktreeCleanupReady); !errors.Is(err, executor.ErrLeaseLost) {
				t.Fatalf("settled disposition ignored real fence/expiry: %v", err)
			}
			if recorder.renewals.Load() != 0 || recorder.dispositions.Load() != 0 {
				t.Fatal("fenced grant wrote workspace evidence")
			}
		})
	}
}
