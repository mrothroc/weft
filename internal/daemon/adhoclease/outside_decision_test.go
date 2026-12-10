package adhoclease_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/outcomefacts"
)

func nativeCandidate(t *testing.T, f *fixture) (context.Context, outcomefacts.Candidate, adhoclease.Grant) {
	t.Helper()
	g := f.grant(t)
	fingerprint, err := daemonproto.AdhocLeaseFingerprint(g.AuthorityID, g.Run.Lease.Token, g.Run.Lease.Generation)
	if err != nil {
		t.Fatal(err)
	}
	source := daemonproto.OutsideDecisionSourceFromAdhoc(daemonproto.OutsideDecisionAdhocSource{Kind: "adhoc", ProviderNamespace: "owner-fixture", EntityRef: g.TaskRef, RunID: g.Run.RunID, Attempt: g.Run.Attempt, ExecutionID: g.OwnerID, LeaseGeneration: g.Run.Lease.Generation, LeaseReferenceDigest: fingerprint})
	payload := json.RawMessage(`{"question":"Choose"}`)
	digest, err := daemonproto.OutsideDecisionPublicationDigest(source, "outcome-fixture", "selected-fixture", payload)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	selection, err := json.Marshal(executor.OutsideDecisionSelection{OutcomeID: "outcome-fixture", OutcomeKind: executor.OutsideDecisionRequired, SourceBinding: raw, ProviderNamespace: "owner-fixture", EntityRef: g.TaskRef, RequestDigest: digest, PayloadRef: "private-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	c := outcomefacts.Candidate{Payload: payload, Event: executor.RunEvent{SchemaVersion: 1, RunID: g.Run.RunID, Attempt: g.Run.Attempt, EventID: "selected-fixture", Producer: "host", Sequence: 1, LeaseGeneration: g.Run.Lease.Generation, Kind: executor.OutsideDecisionSelected, Timestamp: time.Unix(0, f.clock.Load()).UTC(), EvidenceLevel: "selected", Durability: "required", Payload: selection}}
	// This test's native grant is retained through the exact private capture.
	ctx := executor.WithLeaseBinding(t.Context(), g.Binding())
	return ctx, c, g
}

func TestOutsideDecisionNativeAuthority(t *testing.T) {
	for _, arm := range []string{"active", "revoked", "expiry", "foreign-store"} {
		t.Run(arm, func(t *testing.T) {
			f := newFixture(t)
			ctx, c, g := nativeCandidate(t, f)
			path := f.config.Path
			if arm == "foreign-store" {
				path = t.TempDir() + "/daemon.db"
			}
			s := outcomefacts.New(path)
			if arm == "revoked" {
				if err := f.store.RequestRevocation(ctx, g); err != nil {
					t.Fatal(err)
				}
			}
			if arm == "expiry" {
				f.clock.Add(int64(g.TTL))
			}
			_, err := s.SelectNative(ctx, c, f.store.Authority(g))
			if arm == "active" {
				if err != nil {
					t.Fatal(err)
				}
				f.clock.Add(int64(time.Millisecond))
				if _, err = s.SelectNative(ctx, c, f.store.Authority(g)); err != nil {
					t.Fatal("exact native retry changed evidence", err)
				}
			} else if err == nil {
				t.Fatal("invalid native authority admitted")
			}
			facts, e := s.Facts(ctx, c.Event.RunID)
			if e != nil {
				t.Fatal(e)
			}
			want := 0
			if arm == "active" {
				want = 1
			}
			if len(facts) != want {
				t.Fatalf("facts=%d want=%d", len(facts), want)
			}
		})
	}
}

func TestOutsideDecisionRevokeBetweenCheckAndAppend(t *testing.T) {
	f := newFixture(t)
	ctx, c, g := nativeCandidate(t, f)
	// Advisory proof is deliberately separated from append. Channels place revoke
	// exactly between it and the real native authority method; never use a sleep.
	checked, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		if _, err := f.store.Renew(ctx, g); err != nil {
			done <- err
			return
		}
		close(checked)
		<-release
		_, err := outcomefacts.New(f.config.Path).SelectNative(ctx, c, f.store.Authority(g))
		done <- err
	}()
	<-checked
	if err := f.store.RequestRevocation(ctx, g); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("revoke lost to append: %v", err)
	}
	facts, err := outcomefacts.New(f.config.Path).Facts(ctx, c.Event.RunID)
	if err != nil || len(facts) != 0 {
		t.Fatalf("unauthorized fact: %v %v", facts, err)
	}
}

func TestOutsideDecisionNativeWriterSerialization(t *testing.T) {
	f := newFixture(t)
	ctx, c, g := nativeCandidate(t, f)
	// Existing injected owner clock runs after the write reservation. Revoke cannot
	// cross that reservation; the fact commits before the competing revocation.
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	hook := func() { once.Do(func() { close(entered); <-release }) }
	f.onNow.Store(&hook)
	selected := make(chan error, 1)
	go func() {
		_, err := outcomefacts.New(f.config.Path).SelectNative(ctx, c, f.store.Authority(g))
		selected <- err
	}()
	<-entered
	revoked := make(chan error, 1)
	go func() { revoked <- f.store.RequestRevocation(ctx, g) }()
	close(release)
	if err := <-selected; err != nil {
		t.Fatal(err)
	}
	// SQLite can refuse a concurrent writer with BUSY; retry only after selection's
	// explicit commit boundary. No clock/timing assertion is used.
	if err := <-revoked; err != nil {
		if err = f.store.RequestRevocation(ctx, g); err != nil {
			t.Fatal(err)
		}
	}
	facts, err := outcomefacts.New(f.config.Path).Facts(ctx, c.Event.RunID)
	if err != nil || len(facts) != 1 {
		t.Fatalf("authorized historical fact lost: %v %v", facts, err)
	}
}

func TestOutsideDecisionExpiryAtNativeWriter(t *testing.T) {
	f := newFixture(t)
	ctx, c, g := nativeCandidate(t, f)
	// Advance only at the existing injected clock, which is reached after native
	// writer reservation. A cached pre-reservation time would incorrectly admit.
	var once sync.Once
	hook := func() { once.Do(func() { f.clock.Add(int64(g.TTL)) }) }
	f.onNow.Store(&hook)
	_, err := outcomefacts.New(f.config.Path).SelectNative(ctx, c, f.store.Authority(g))
	var lost *executor.LeaseLostError
	if !errors.As(err, &lost) || lost.Loss.Reason != executor.LeaseLossExpired {
		t.Fatalf("expired native writer admitted: %v", err)
	}
	facts, err := outcomefacts.New(f.config.Path).Facts(ctx, c.Event.RunID)
	if err != nil || len(facts) != 0 {
		t.Fatal("expired native fact", facts, err)
	}
}

// No provider selection RPC exists for host-native authorization. The historical
// provider port here deliberately refuses every read; selected delivery needs none.
type nativeOwner struct{}

func (nativeOwner) PinnedNamespace() string { return "owner-fixture" }
func (nativeOwner) SelectionRead(context.Context, daemonproto.OutsideDecisionSelectionReadParams) (daemonproto.OutsideDecisionSelectionReadResult, error) {
	return daemonproto.OutsideDecisionSelectionReadResult{}, errors.New("unexpected provider selection read")
}
func (nativeOwner) PublicationRead(context.Context, daemonproto.OutsideDecisionPublicationReadParams) (daemonproto.OutsideDecisionPublicationReadResult, error) {
	return daemonproto.OutsideDecisionPublicationReadResult{}, errors.New("publication not yet delivered")
}
func TestOutsideDecisionNativeSink(t *testing.T) {
	f := newFixture(t)
	ctx, c, g := nativeCandidate(t, f)
	selected, err := executor.DecodeOutsideDecisionSelected(c.Event.Payload)
	if err != nil {
		t.Fatal(err)
	}
	source, err := daemonproto.DecodeOutsideDecisionSource(selected.SourceBinding)
	if err != nil {
		t.Fatal(err)
	}
	sink, err := outcomefacts.NewNativeSink(outcomefacts.New(f.config.Path), f.store.Authority(g), nativeOwner{}, source, func(context.Context, string) (json.RawMessage, error) { return c.Payload, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := sink.Deliver(ctx, c.Event)
	if err != nil {
		t.Fatal(err)
	}
	if receipt.Guarantee != executor.OutsideDecisionFactGuarantee || executor.ValidateEventReceipt(c.Event, receipt) != nil {
		t.Fatal("native delivery did not durably acknowledge exact selection")
	}
	if err = f.store.RequestRevocation(ctx, g); err != nil {
		t.Fatal(err)
	}
	// A fresh delivery cannot borrow the prior receipt as current effect authority.
	if _, err = sink.Deliver(ctx, c.Event); !errors.Is(err, executor.ErrLeaseLost) {
		t.Fatalf("revoked native sink borrowed old authorization: %v", err)
	}
}
