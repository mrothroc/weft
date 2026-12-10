//go:build unix

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/testutil/workspacerecordfake"
)

func TestWorkspaceResultReconciliationRefusals(t *testing.T) {
	for _, fault := range []string{"persistent", "identity", "quarantine"} {
		t.Run(fault, func(t *testing.T) {
			f := newTrustWorkspace(t, true)
			h, c, clock := resultAuthority(t, f)
			initial, failed := make(chan struct{}), make(chan error, 4)
			provider := workspacerecordfake.New(f.provider, func(executor.LeaseRef) workspacerecordfake.Hooks {
				return workspacerecordfake.Hooks{
					Before: func(call workspacerecordfake.Call) context.Context {
						if call.Ordinal == 2 || fault == "persistent" && call.Ordinal > 2 {
							ctx, cancel := context.WithDeadline(call.Context, time.Unix(1, 0))
							cancel()
							return ctx
						}
						return nil
					}, After: func(call workspacerecordfake.Call, err error) {
						if call.Ordinal == 1 {
							close(initial)
						} else {
							failed <- err
						}
					},
				}
			})
			scoped, p := scopeRunWorkspace(provider, h)
			defer func() { _ = p.closeObservation() }()
			ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
			if err != nil {
				t.Fatal(err)
			}
			<-initial
			clock.advance(time.Second)
			if err := c.renew(false, false); err != nil {
				t.Fatal(err)
			}
			if err := <-failed; !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
			dir := filepath.Dir(ws.RootDir)
			switch fault {
			case "identity":
				path := filepath.Join(dir, "record.json")
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				var record executor.WorktreeRecord
				if err := json.Unmarshal(data, &record); err != nil {
					t.Fatal(err)
				}
				record.LeaseGeneration = "other"
				data, err = json.Marshal(record)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			case "quarantine":
				if err := os.WriteFile(filepath.Join(dir, "quarantine.json"), []byte("{}"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			err = executor.ReconcileWorkspaceResult(h.Context(), scoped, ws, h.binding.Lease)
			var recovery *executor.WorkspaceResultRecoveryError
			if !errors.As(err, &recovery) {
				t.Fatalf("%s must retain typed recovery: %v", fault, err)
			}
			if _, err := os.Stat(ws.RootDir); err != nil {
				t.Fatal("recovery destroyed workspace", err)
			}
			if err := p.Cleanup(h.Context(), ws); err == nil {
				t.Fatal("failed readiness allowed cleanup")
			}
			if fault == "quarantine" {
				if _, err := os.Stat(filepath.Join(dir, "quarantine.json")); err != nil {
					t.Fatal("quarantine cleared", err)
				}
			}
		})
	}
}

func TestWorkspaceResultReconciliationUnjoinedAndLostAuthority(t *testing.T) {
	for _, fault := range []string{"unjoined", "loss", "expiry"} {
		t.Run(fault, func(t *testing.T) {
			f := newTrustWorkspace(t, true)
			h, c, clock := resultAuthority(t, f)
			dispositions := &atomic.Int32{}
			f.provider = &resultDispositionCounter{f.provider, dispositions}
			failed := make(chan struct{})
			initial, parked, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var released atomic.Bool
			unblock := func() {
				if released.CompareAndSwap(false, true) {
					close(release)
				}
			}
			defer unblock()
			var calls atomic.Int32
			provider := workspacerecordfake.New(f.provider, func(executor.LeaseRef) workspacerecordfake.Hooks {
				return workspacerecordfake.Hooks{
					Before: func(call workspacerecordfake.Call) context.Context {
						calls.Add(1)
						if call.Ordinal == 2 {
							expired, cancel := context.WithDeadline(call.Context, time.Unix(1, 0))
							cancel()
							return expired
						}
						if call.Ordinal == 3 {
							close(parked)
							<-release
						}
						return nil
					},
					After: func(call workspacerecordfake.Call, _ error) {
						if call.Ordinal == 1 {
							close(initial)
						}
						if call.Ordinal == 2 {
							close(failed)
						}
					},
				}
			})
			scoped, p := scopeRunWorkspace(provider, h)
			defer func() { unblock(); _ = p.closeObservation() }()
			ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
			if err != nil {
				t.Fatal(err)
			}
			<-initial
			clock.advance(time.Second)
			if err := c.renew(false, false); err != nil {
				t.Fatal(err)
			}
			<-failed
			clock.advance(time.Second)
			if err := c.renew(false, false); err != nil {
				t.Fatal(err)
			}
			<-parked
			clock.advance(time.Second)
			if err := c.renew(false, false); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(h.Context())
			defer cancel()
			join, err := p.beginResultReconciliation(ctx, ws, h.binding.Lease)
			if err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "unjoined":
				cancel()
			case "loss":
				h.Lose(executor.LeaseLossOwnerMismatch, errors.New("fixture loss"))
			case "expiry":
				clock.advance(time.Minute)
				if err := h.Check(); err == nil {
					t.Fatal("authority did not expire")
				}
			}
			if err := join(); err == nil {
				t.Fatal("unjoined or lost writer passed readiness")
			}
			if !executor.WorktreeRecordActivityStale(ws.RootDir) {
				t.Fatal("unjoined physical writer has no hold")
			}
			dispositionErr := executor.NotifyWorkspaceDisposition(h.Context(), scoped, ws, executor.WorktreeRecoveryUnsettled)
			if fault == "unjoined" && dispositionErr == nil {
				t.Fatal("cached readiness failure did not refuse recovery disposition")
			}
			if dispositions.Load() != 0 {
				t.Fatal("failed readiness forwarded a disposition to the unjoined provisioner")
			}

			unblock()
			c.observer.mu.Lock()
			s := c.observer.subscriptions[h.binding.Lease]
			c.observer.mu.Unlock()
			<-s.done
			if calls.Load() != 3 {
				t.Fatalf("replay admitted after authority/budget ended: %d", calls.Load())
			}
			if err := p.Cleanup(h.Context(), ws); err == nil {
				t.Fatal("late physical join authorized cleanup")
			}
			if _, err := os.Stat(ws.RootDir); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Count preservation too: an unjoined recorder may still own the raw provider's
// mutex, so even recovery disposition must stop at the failed closure.
type resultDispositionCounter struct {
	executor.LeaseWorkspaceProvisioner
	calls *atomic.Int32
}

func (p *resultDispositionCounter) ScopeManagedLease(ref executor.LeaseRef, cadence time.Duration, anchor time.Time) (executor.LeaseWorkspaceProvisioner, error) {
	scoped, err := p.LeaseWorkspaceProvisioner.ScopeManagedLease(ref, cadence, anchor)
	if err != nil {
		return nil, err
	}
	return &resultDispositionCounter{scoped, p.calls}, nil
}
func (p *resultDispositionCounter) RecordWorkspaceDisposition(ctx context.Context, ws *executor.Workspace, value string) error {
	p.calls.Add(1)
	return p.LeaseWorkspaceProvisioner.RecordWorkspaceDisposition(ctx, ws, value)
}
