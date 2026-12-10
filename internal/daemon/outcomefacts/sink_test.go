package outcomefacts

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

// Test authority port: this exercises core's ordering/readback, not the future
// native provider repository. P2 must run the native serialization driver.
type selectionOwner struct {
	*receiptOwner
	mu                             sync.Mutex
	revoked, authorized, lostReply bool
	before                         func()
}

func (o *selectionOwner) SelectionAuthorize(_ context.Context, p daemonproto.OutsideDecisionSelectionAuthorizeParams) (daemonproto.OutsideDecisionSelectionAuthorizeResult, error) {
	if o.before != nil {
		o.before()
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.revoked {
		return daemonproto.OutsideDecisionSelectionAuthorizeResult{}, errors.New("owner fenced selection")
	}
	o.authorized = true
	if o.lostReply {
		return daemonproto.OutsideDecisionSelectionAuthorizeResult{}, errors.New("authorization reply lost")
	}
	return daemonproto.OutsideDecisionSelectionAuthorizeResult{Version: 1, ProviderNamespace: p.ExpectedProviderNamespace, Receipt: o.selection}, nil
}
func (o *selectionOwner) SelectionRead(ctx context.Context, p daemonproto.OutsideDecisionSelectionReadParams) (daemonproto.OutsideDecisionSelectionReadResult, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if !o.authorized {
		return daemonproto.OutsideDecisionSelectionReadResult{}, errors.New("authorization not committed")
	}
	return o.receiptOwner.SelectionRead(ctx, p)
}
func sinkAuthority(t *testing.T, c Candidate) daemonproto.OutsideDecisionAuthority {
	t.Helper()
	_, source, err := validateCandidate(c)
	if err != nil {
		t.Fatal(err)
	}
	lease := executor.LeaseRef{Token: "private-token-fixture", Generation: c.Event.LeaseGeneration}
	worker := daemonproto.OutsideDecisionWorkerSource{Kind: "worker", Admission: *source.Admission, EntityRef: source.EntityRef, Attempt: source.Attempt, ExecutionID: source.ExecutionID, LeaseGeneration: source.LeaseGeneration, LeaseReferenceDigest: source.LeaseReferenceDigest}
	return daemonproto.OutsideDecisionAuthority{Kind: "worker", Worker: &daemonproto.OutsideDecisionWorkerAuthority{Source: worker, Run: executor.RunBinding{RunID: c.Event.RunID, ProviderAdmissionKey: source.Admission.ProviderAdmissionKey, Attempt: c.Event.Attempt, DispatchedAt: c.Event.Timestamp, Placement: "pool", Lease: lease}, ExecutionID: source.ExecutionID, Lease: lease, LeaseToken: lease.Token}}
}
func TestOutsideDecisionSinkAuthorityOrdering(t *testing.T) {
	for _, arm := range []string{"revoke-first", "authorization-first", "reply-lost"} {
		t.Run(arm, func(t *testing.T) {
			c := factFixture(t)
			s := New(filepath.Join(t.TempDir(), "daemon.db"))
			owner := &selectionOwner{receiptOwner: newReceiptOwner(t, c), lostReply: arm == "reply-lost"}
			entered, release := make(chan struct{}), make(chan struct{})
			if arm == "revoke-first" {
				owner.before = func() { close(entered); <-release }
			}
			sink, err := NewSink(s, owner, sinkAuthority(t, c), func(context.Context, string) (json.RawMessage, error) { return c.Payload, nil }, nil)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { _, err := sink.Deliver(t.Context(), c.Event); done <- err }()
			if arm == "revoke-first" {
				<-entered
				owner.mu.Lock()
				owner.revoked = true
				owner.mu.Unlock()
				close(release)
			}
			err = <-done
			if (arm == "authorization-first") != (err == nil) {
				t.Fatalf("delivery: %v", err)
			}
			owner.mu.Lock()
			owner.revoked = true
			owner.mu.Unlock()
			i, err := NewImporter(New(s.path), owner)
			if err != nil {
				t.Fatal(err)
			}
			_, err = i.ReconcileSelection(t.Context(), c.Event.EventID, "")
			if (arm != "revoke-first") != (err == nil) {
				t.Fatalf("exact historical import: %v", err)
			}
			facts, err := s.Facts(t.Context(), c.Event.RunID)
			if err != nil {
				t.Fatal(err)
			}
			want := 1
			if arm == "revoke-first" {
				want = 0
			}
			if len(facts) != want {
				t.Fatalf("facts=%d want=%d", len(facts), want)
			}
		})
	}
}

func TestProviderAdmissionKeyMissingBeforeEffect(t *testing.T) {
	c := factFixture(t)
	authority := sinkAuthority(t, c)
	authority.Worker.Run.ProviderAdmissionKey = ""
	path := filepath.Join(t.TempDir(), "daemon.db")
	payloadReads := 0
	_, err := NewSink(New(path), &selectionOwner{receiptOwner: newReceiptOwner(t, c)}, authority, func(context.Context, string) (json.RawMessage, error) { payloadReads++; return c.Payload, nil }, nil)
	var missing *executor.MissingProviderAdmissionKeyError
	if !errors.As(err, &missing) || missing.Reason() != "missing_provider_admission_key" {
		t.Fatalf("missing admitted key not typed: %v", err)
	}
	if payloadReads != 0 {
		t.Fatal("missing-key refusal performed payload effect")
	}
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("missing-key refusal opened store", err)
	}
}
