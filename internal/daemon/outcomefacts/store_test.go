package outcomefacts

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func factFixture(t *testing.T) Candidate {
	t.Helper()
	fingerprint, err := daemonproto.OutsideDecisionLeaseDigest("owner-fixture", executor.LeaseRef{Token: "private-token-fixture", Generation: "grant-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	source := daemonproto.OutsideDecisionSourceFromWorker(daemonproto.OutsideDecisionWorkerSource{Kind: "worker", Admission: daemonproto.OutsideDecisionAdmissionIdentity{ProviderNamespace: "owner-fixture", RepoRoot: "/fixture/project", ProviderAdmissionKey: "provider-key", RunID: "run-fixture"}, EntityRef: "item-fixture", Attempt: 1, ExecutionID: "execution-fixture", LeaseGeneration: "grant-fixture", LeaseReferenceDigest: fingerprint})
	payload := json.RawMessage(`{"question":"Which path?","options":["retry"]}`)
	digest, err := daemonproto.OutsideDecisionPublicationDigest(source, "outcome-fixture", "selected-fixture", payload)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(executor.OutsideDecisionSelection{OutcomeID: "outcome-fixture", OutcomeKind: executor.OutsideDecisionRequired, SourceBinding: binding, ProviderNamespace: "owner-fixture", EntityRef: "item-fixture", RequestDigest: digest, PayloadRef: "private-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	return Candidate{Event: executor.RunEvent{SchemaVersion: 1, RunID: "run-fixture", Attempt: 1, EventID: "selected-fixture", Producer: "worker", Sequence: 4, LeaseGeneration: "grant-fixture", Kind: executor.OutsideDecisionSelected, Timestamp: time.Date(2026, 10, 29, 0, 0, 0, 0, time.UTC), EvidenceLevel: "selected", Durability: "required", Payload: data}, Payload: payload}
}
func stringRepeat(s string, n int) string {
	out := ""
	for range n {
		out += s
	}
	return out
}

func TestOutsideDecisionStore(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "daemon.db")
	s := New(path)
	c := factFixture(t)
	if err := s.Stage(ctx, c); err != nil {
		t.Fatal(err)
	}
	if facts, err := s.Facts(ctx, c.Event.RunID); err != nil || len(facts) != 0 {
		t.Fatalf("candidate became fact: %v %v", facts, err)
	}
	if err := s.importAuthorizedOutcome(ctx, verifiedSelection{}); err == nil {
		t.Fatal("zero capability imported")
	}
	owner := newReceiptOwner(t, c)
	importer, err := NewImporter(s, owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = importer.ReconcileSelection(ctx, c.Event.EventID, ""); err != nil {
		t.Fatal(err)
	}
	// Crash/reopen and exact retry preserve the original fact and provenance.
	importer, err = NewImporter(New(path), owner)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = importer.ReconcileSelection(ctx, c.Event.EventID, ""); err != nil {
		t.Fatal(err)
	}
	facts, err := New(path).Facts(ctx, c.Event.RunID)
	if err != nil || len(facts) != 1 {
		t.Fatalf("restart: %v %v", facts, err)
	}
	c.Event.Sequence++
	if err = New(path).Stage(ctx, c); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed candidate accepted: %v", err)
	}
	owner.readAllowed = false
	if _, err = importer.ReconcileSelection(ctx, c.Event.EventID, ""); err == nil {
		t.Fatal("historical read needs current authentication even on exact retry")
	}
}

func TestOutsideDecisionConfirmation(t *testing.T) {
	for _, beforeSelection := range []bool{true, false} {
		t.Run(map[bool]string{true: "without-selection", false: "with-selection"}[beforeSelection], func(t *testing.T) {
			ctx := t.Context()
			s := New(filepath.Join(t.TempDir(), "daemon.db"))
			c := factFixture(t)
			if err := s.Stage(ctx, c); err != nil {
				t.Fatal(err)
			}
			owner := newReceiptOwner(t, c)
			i, err := NewImporter(s, owner)
			if err != nil {
				t.Fatal(err)
			}
			p, source, err := validateCandidate(c)
			if err != nil {
				t.Fatal(err)
			}
			binding, err := daemonproto.OutsideDecisionSourceDigest(source)
			if err != nil {
				t.Fatal(err)
			}
			r := daemonproto.OutsideDecisionPublicationReceipt{Version: 1, ReceiptID: "publication-receipt", ProviderNamespace: p.ProviderNamespace, OutcomeID: p.OutcomeID, SelectedEventID: c.Event.EventID, EntityRef: p.EntityRef, DecisionID: "decision-fixture", DecisionRevision: "revision-fixture", RequestDigest: p.RequestDigest, AcknowledgedAt: c.Event.Timestamp, SourceBindingDigest: binding}
			digest, err := daemonproto.DispatchRequestDigest(rawReceipt(r))
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(executor.OutsideDecisionConfirmation{OutcomeID: p.OutcomeID, SelectedEventID: c.Event.EventID, SelectedRequestDigest: p.RequestDigest, ProviderNamespace: p.ProviderNamespace, DecisionID: r.DecisionID, PublicationReceiptID: r.ReceiptID, PublicationReceiptDigest: digest, AcknowledgedAt: r.AcknowledgedAt})
			if err != nil {
				t.Fatal(err)
			}
			e := c.Event
			e.EventID = "confirmation-fixture"
			e.Sequence++
			e.Kind = executor.OutsideDecisionDeliveryConfirmed
			e.Payload = raw
			if _, err = i.ReconcileConfirmation(ctx, e, ""); err == nil {
				t.Fatal("missing publication receipt confirmed")
			}
			owner.publication = &r
			if beforeSelection {
				if _, err = i.ReconcileConfirmation(ctx, e, ""); err == nil {
					t.Fatal("missing selection confirmed")
				}
				return
			}
			if _, err = i.ReconcileSelection(ctx, c.Event.EventID, ""); err != nil {
				t.Fatal(err)
			}
			if _, err = i.ReconcileConfirmation(ctx, e, ""); err != nil {
				t.Fatal(err)
			}
			if _, err = i.ReconcileConfirmation(ctx, e, ""); err != nil {
				t.Fatal(err)
			}
			facts, err := s.Facts(ctx, e.RunID)
			if err != nil || len(facts) != 2 {
				t.Fatalf("facts: %v %v", facts, err)
			}
			e.Payload = json.RawMessage(`{"changed":true}`)
			if _, err = i.ReconcileConfirmation(ctx, e, ""); err == nil {
				t.Fatal("changed confirmation accepted")
			}
		})
	}
}

func TestOutsideDecisionForgedReceipt(t *testing.T) {
	for _, arm := range []string{"namespace", "root", "provider-key", "run", "attempt", "generation", "sequence", "event-digest", "publication-digest"} {
		t.Run(arm, func(t *testing.T) {
			s := New(filepath.Join(t.TempDir(), "daemon.db"))
			c := factFixture(t)
			if err := s.Stage(t.Context(), c); err != nil {
				t.Fatal(err)
			}
			owner := newReceiptOwner(t, c)
			switch arm {
			case "namespace":
				owner.selection.AuthorityNamespace = "foreign"
			case "root":
				owner.selection.Source.Admission.RepoRoot = "/foreign/root"
			case "provider-key":
				owner.selection.Source.Admission.ProviderAdmissionKey = "producer-key"
			case "run":
				owner.selection.Source.Admission.RunID = "replacement-run"
			case "attempt":
				owner.selection.Source.Attempt++
			case "generation":
				owner.selection.Source.LeaseGeneration = "replacement-grant"
			case "sequence":
				owner.selection.Sequence++
			case "event-digest":
				owner.selection.EventDigest = stringRepeat("b", 64)
			case "publication-digest":
				owner.selection.PublicationDigest = stringRepeat("b", 64)
			}
			i, err := NewImporter(s, owner)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = i.ReconcileSelection(t.Context(), c.Event.EventID, ""); err == nil {
				t.Fatal("forged/changed receipt imported")
			}
			facts, err := s.Facts(t.Context(), c.Event.RunID)
			if err != nil || len(facts) != 0 {
				t.Fatalf("forged fact retained: %v %v", facts, err)
			}
		})
	}
}
func TestOutsideDecisionColdRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "daemon.db")
	s := New(path)
	if facts, err := s.Facts(t.Context(), "unknown"); err != nil || len(facts) != 0 {
		t.Fatal(facts, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("cold read created database", err)
	}
}
