//go:build unix

package worker

import (
	"context"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/testutil/workspacerecordfake"
)

func TestWorkspaceResultCutoffOrdersAcceptedPublication(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, c, clock := resultAuthority(t, f)
	scoped, p := scopeRunWorkspace(f.provider, h)
	defer func() { _ = p.closeObservation() }()
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	// Holding observer metadata stalls acceptance at its publication boundary.
	// The controller lock must remain held there, closing the previous gap.
	c.observer.mu.Lock()
	c.renewer = renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		now := clock.now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
	})
	clock.advance(time.Second)
	renewed := make(chan error, 1)
	// The scheduled watchdog is installed immediately before publication while
	// controller metadata is still held; this channel establishes that boundary.
	publishing := make(chan struct{})
	c.schedule = func(time.Duration, func()) renewalTimer { close(publishing); return renewalManualTimer{} }
	go func() { renewed <- c.renew(false, false) }()
	<-publishing
	if c.mu.TryLock() {
		c.mu.Unlock()
		c.observer.mu.Unlock()
		t.Fatal("acceptance unlocked before metadata publication")
	}
	c.observer.mu.Unlock()
	if err := <-renewed; err != nil {
		t.Fatal(err)
	}
	join, err := p.beginResultReconciliation(h.Context(), ws, h.binding.Lease)
	if err != nil {
		t.Fatal(err)
	}
	if err := join(); err != nil {
		t.Fatal(err)
	}
	frontier, closed := c.observer.recordingFrontier(h.binding.Lease)
	if frontier != 2 || !closed {
		t.Fatalf("pre-cutoff acceptance omitted: %d %v", frontier, closed)
	}
	facts := snapshotAcceptedRenewalObservation(c)
	if facts["recording_frontier_epoch"] != frontier || facts["recording_closed"] != true || facts["observation_scope"] != "recording-frontier" {
		t.Fatalf("incorrect recording disclosure: %v", facts)
	}
}

func TestWorkspaceResultCutoffExcludesPendingRPC(t *testing.T) {
	f := newTrustWorkspace(t, true)
	h, c, clock := resultAuthority(t, f)
	initial := make(chan struct{})
	provider := workspacerecordfake.New(f.provider, func(executor.LeaseRef) workspacerecordfake.Hooks {
		return workspacerecordfake.Hooks{After: func(workspacerecordfake.Call, error) { close(initial) }}
	})
	scoped, p := scopeRunWorkspace(provider, h)
	defer func() { _ = p.closeObservation() }()
	ws, err := scoped.Provision(h.Context(), executor.ProvisionOptsFromLease(*f.lease))
	if err != nil {
		t.Fatal(err)
	}
	<-initial
	entered, release := make(chan struct{}), make(chan struct{})
	c.renewer = renewalFunc(func(_ context.Context, ref executor.LeaseRef) (LeaseRenewal, error) {
		close(entered)
		<-release
		now := clock.now()
		return LeaseRenewal{Lease: ref, ServerTime: now, ExpiresAt: now.Add(time.Minute)}, nil
	})
	renewed := make(chan error, 1)
	clock.advance(time.Second)
	go func() { renewed <- c.renew(false, false) }()
	<-entered
	join, err := p.beginResultReconciliation(h.Context(), ws, h.binding.Lease)
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-renewed; err != nil {
		t.Fatal(err)
	}
	if err := join(); err != nil {
		t.Fatal(err)
	}
	if err := p.closeObservation(); err != nil {
		t.Fatal(err)
	}
	_, stale, accepted, persisted, _, state := c.observer.status(h.binding.Lease)
	facts := snapshotAcceptedRenewalObservation(c)
	if facts["accepted_record_epoch"] != accepted || facts["persisted_record_epoch"] != persisted || facts["recording_frontier_epoch"] != uint64(1) || facts["recording_closed"] != true || facts["record_state"] != "recorded" {
		t.Fatalf("dishonest cutoff observation: %v", facts)
	}
	if accepted != 2 || persisted != 1 || stale || state != "recorded" {
		t.Fatalf("post-cutoff RPC became physical work: %d %d %v %s", accepted, persisted, stale, state)
	}
}
