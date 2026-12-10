package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type providerEpochLedger interface {
	BeginProviderEpoch(context.Context, Record) (daemonproto.DispatchLifecycleOpenParams, error)
	RecordProviderHandle(context.Context, Record, daemonproto.DispatchLifecycleOpenParams, json.RawMessage) (daemonproto.DispatchLifecycleReadParams, error)
}

func epochPort(t *testing.T, s *Store) providerEpochLedger {
	t.Helper()
	p, ok := any(s).(providerEpochLedger)
	if !ok {
		t.Fatal("missing durable provider epoch ledger")
	}
	return p
}

func publishedPreparation(t *testing.T) (*Store, Record) {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	p := preparationPort(t, s)
	c := candidate()
	c.Digest = digest([]byte("prepared-input"))
	c.SessionRef = "reserved-session"
	if err := p.PrepareSession(t.Context(), c.Scope, c.Kind, c.Key, c.Digest, prepRequest(t, "epoch-prep"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := p.RecordReservation(t.Context(), "epoch-prep", prepGrant(t, "epoch-prep"), time.Now()); err != nil {
		t.Fatal(err)
	}
	r, _, err := p.PublishPreparation(t.Context(), c, "epoch-prep", "", func() string { return "epoch-run" })
	if err != nil {
		t.Fatal(err)
	}
	return s, r
}

func epochResponse(t *testing.T, p daemonproto.DispatchLifecycleOpenParams) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(daemonproto.DispatchLifecycleOpenResult{Version: 1, Binding: p.Binding, ProviderNamespace: p.ExpectedProviderNamespace, Handle: daemonproto.DispatchLifecycleHandle{Generation: p.Generation, ClaimID: p.ClaimID, Token: "private-handle-canary"}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestProviderEpochPersistsBeforeOpenAndFencesLateAck(t *testing.T) {
	s, r := publishedPreparation(t)
	p := epochPort(t, s)
	first, err := p.BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if first.Generation != "1" || first.ClaimID == "" || first.OwnershipToken != "private-owner-canary" || first.Binding.RunID != r.Run.RunID || first.Binding.SessionID != r.SessionRef {
		t.Fatal("invalid persisted open intent")
	}
	second, err := epochPort(t, New(s.path)).BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if second.Generation != "2" || second.ClaimID == first.ClaimID {
		t.Fatal("restart reused old epoch")
	}
	// Recovery generation is deliberately unchanged: only the provider epoch
	// must fence this acknowledgement.
	if _, err = p.RecordProviderHandle(t.Context(), r, first, epochResponse(t, first)); !errors.Is(err, ErrConflict) {
		t.Fatal("stale open acknowledgement published", err)
	}
	read, err := p.RecordProviderHandle(t.Context(), r, second, epochResponse(t, second))
	if err != nil {
		t.Fatal(err)
	}
	if read.Handle.Generation != "2" || read.Handle.ClaimID != second.ClaimID || read.Handle.Token != "private-handle-canary" {
		t.Fatal("current handle not saved exactly")
	}
	if _, err = p.RecordProviderHandle(t.Context(), r, second, epochResponse(t, second)); err != nil {
		t.Fatal("exact open acknowledgement replay failed", err)
	}
	view, err := s.InspectRecovery(t.Context(), RecoverySelector{Key: r.Key, RunID: r.Run.RunID}, "operator")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "private-owner-canary") || strings.Contains(string(encoded), "private-handle-canary") {
		t.Fatal("private authority entered inspection")
	}
}

func TestProviderEpochRejectsChangedBindingAndMalformedOriginal(t *testing.T) {
	s, r := publishedPreparation(t)
	p := epochPort(t, s)
	first, err := p.BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{"namespace", "claim", "run", "duplicate", "token"} {
		t.Run(change, func(t *testing.T) {
			raw := epochResponse(t, first)
			switch change {
			case "namespace":
				raw = json.RawMessage(strings.Replace(string(raw), `"provider_namespace":"provider-ns"`, `"provider_namespace":"other"`, 1))
			case "claim":
				raw = json.RawMessage(strings.Replace(string(raw), first.ClaimID, "foreign-claim", 1))
			case "run":
				raw = json.RawMessage(strings.Replace(string(raw), r.Run.RunID, "foreign-run", 1))
			case "duplicate":
				raw = json.RawMessage(strings.Replace(string(raw), `"version":1`, `"version":1,"version":1`, 1))
			case "token":
				if _, err := p.RecordProviderHandle(t.Context(), r, first, raw); err != nil {
					t.Fatal(err)
				}
				raw = json.RawMessage(strings.Replace(string(raw), "private-handle-canary", "changed-private-handle", 1))
			}
			if _, err := p.RecordProviderHandle(t.Context(), r, first, raw); err == nil {
				t.Fatal("unverified handle admitted")
			}
		})
	}
}

func TestProviderEpochRefusesOperatorRecoveryAndOverflow(t *testing.T) {
	s, r := publishedPreparation(t)
	p := epochPort(t, s)
	first, err := p.BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		v, e := loadSubmission(t.Context(), c, r)
		if e != nil {
			return e
		}
		v.Generation++
		return saveSubmission(t.Context(), c, r, v)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = p.RecordProviderHandle(t.Context(), r, first, epochResponse(t, first)); !errors.Is(err, ErrRecovery) {
		t.Fatal("recovery generation failed to fence ack", err)
	}
	if _, err = p.BeginProviderEpoch(t.Context(), r); !errors.Is(err, ErrRecovery) {
		t.Fatal("stale recovery observer advanced epoch", err)
	}
	r.ObservedRecoveryGeneration = 1
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		v, e := loadSubmission(t.Context(), c, r)
		if e != nil {
			return e
		}
		v.RecoveryID = "active-recovery"
		return saveSubmission(t.Context(), c, r, v)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = p.BeginProviderEpoch(t.Context(), r); !errors.Is(err, ErrRecovery) {
		t.Fatal("active recovery admitted automatic epoch", err)
	}
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		v, e := loadSubmission(t.Context(), c, r)
		if e != nil {
			return e
		}
		v.RecoveryID = ""
		if e = saveSubmission(t.Context(), c, r, v); e != nil {
			return e
		}
		_, e = c.ExecContext(t.Context(), "UPDATE dispatch_provider_handles SET generation=?", int64(math.MaxInt64))
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = p.BeginProviderEpoch(t.Context(), r); err == nil {
		t.Fatal("provider epoch overflow admitted")
	}
}

func TestProviderEpochLegacyRowsStayLegacy(t *testing.T) {
	s, r := journalFixture(t)
	p := epochPort(t, s)
	if _, err := p.BeginProviderEpoch(t.Context(), r); !errors.Is(err, ErrLegacy) {
		t.Fatal("legacy occurrence silently gained authority", err)
	}
}

func TestProviderEpochGenerationAloneFencesAcknowledgement(t *testing.T) {
	s, r := publishedPreparation(t)
	p := epochPort(t, s)
	first, err := p.BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		_, e := c.ExecContext(t.Context(), "UPDATE dispatch_provider_handles SET generation=generation+1")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = p.RecordProviderHandle(t.Context(), r, first, epochResponse(t, first)); !errors.Is(err, ErrConflict) {
		t.Fatal("generation-only advance failed to fence acknowledgement", err)
	}
}

func TestProviderEpochClaimAloneFencesAcknowledgement(t *testing.T) {
	s, r := publishedPreparation(t)
	p := epochPort(t, s)
	first, err := p.BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		_, e := c.ExecContext(t.Context(), "UPDATE dispatch_provider_handles SET claim_id='different-claim'")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = p.RecordProviderHandle(t.Context(), r, first, epochResponse(t, first)); !errors.Is(err, ErrConflict) {
		t.Fatal("claim-only advance failed to fence acknowledgement", err)
	}
}

func TestProviderEpochHighWaterAndProviderKeySurviveCandidateReplacement(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	p := preparationPort(t, s)
	c := candidate()
	c.Kind = "redispatch"
	c.Digest = digest([]byte("redispatch-input"))
	prepare := func(id, session string) {
		t.Helper()
		request, err := daemonproto.DecodeWorkSessionReserveParams(prepRequest(t, id))
		if err != nil {
			t.Fatal(err)
		}
		request.Begin.ExecutionSource = "redispatch"
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		if err = p.PrepareSession(t.Context(), c.Scope, c.Kind, c.Key, c.Digest, raw, time.Now()); err != nil {
			t.Fatal(err)
		}
		grant := daemonproto.WorkSessionReserveResult{Version: 1, PreparationID: id, ProviderNamespace: "provider-ns", SessionID: session, OwnershipToken: "private-owner-canary", State: "reserved"}
		raw, err = json.Marshal(grant)
		if err != nil {
			t.Fatal(err)
		}
		if err = p.RecordReservation(t.Context(), id, raw, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	prepare("first", "first-session")
	c.SessionRef = "first-session"
	first, _, err := p.PublishPreparation(t.Context(), c, "first", "escalation", func() string { return "first-run" })
	if err != nil {
		t.Fatal(err)
	}
	firstEpoch, err := epochPort(t, s).BeginProviderEpoch(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	// Seed an already acknowledged rejected candidate to isolate journal
	// replacement identity. Provider compensation is proved by separate tests.
	if err = s.immediate(t.Context(), func(conn *sql.Conn) error {
		v, e := loadSubmission(t.Context(), conn, first)
		if e != nil {
			return e
		}
		v.Sealed = true
		v.Outcome = "rejected"
		v.Effects["abandon"] = Effect{ID: "done", State: "ack"}
		v.Effects["seal_rejected"] = Effect{ID: "sealed", State: "ack"}
		return saveSubmission(t.Context(), conn, first, v)
	}); err != nil {
		t.Fatal(err)
	}
	c.RetiringRun = first.Run.RunID
	c.SessionRef = "second-session"
	c.PredecessorRunID = first.Run.RunID
	if _, _, err = s.Resolve(t.Context(), c, func() string { return "unfenced-run" }); !errors.Is(err, ErrRecovery) {
		t.Fatal("legacy replacement bypassed new preparation", err)
	}
	prepare("second", "second-session")
	second, _, err := p.PublishPreparation(t.Context(), c, "second", "escalation", func() string { return "second-run" })
	if err != nil {
		t.Fatal(err)
	}
	stored, err := s.Lookup(t.Context(), c.Scope, c.Kind, c.Key, c.Digest)
	if err != nil {
		t.Fatal(err)
	}
	if second.ProviderAdmissionKey == first.ProviderAdmissionKey || stored.ProviderAdmissionKey != second.ProviderAdmissionKey {
		t.Fatal("replacement provider key not durably advanced")
	}
	secondEpoch, err := epochPort(t, New(s.path)).BeginProviderEpoch(t.Context(), second)
	if err != nil {
		t.Fatal(err)
	}
	if secondEpoch.Generation != "2" || firstEpoch.Generation != "1" || secondEpoch.Binding.RunID != second.Run.RunID {
		t.Fatal("replacement reset occurrence epoch")
	}
	if _, err = epochPort(t, s).RecordProviderHandle(t.Context(), first, firstEpoch, epochResponse(t, firstEpoch)); err == nil {
		t.Fatal("predecessor acknowledgement overwrote successor")
	}
}

func TestProviderPreparationBlocksLegacySettlementEntrypoints(t *testing.T) {
	s, r := publishedPreparation(t)
	if _, err := s.BeginSubmission(t.Context(), r, DedupContract, "provider-ns", time.Now(), func(executor.RunAdmission) ([]byte, error) {
		t.Error("legacy builder reached")
		return []byte(`{}`), nil
	}); !errors.Is(err, ErrRecovery) {
		t.Fatal("legacy submission bypassed provider epoch", err)
	}
	if _, err := s.SealUnused(t.Context(), r); !errors.Is(err, ErrRecovery) {
		t.Fatal("legacy sealing bypassed provider epoch", err)
	}
	if err := s.AckEffect(t.Context(), r, 0, "abandon", "made-up"); !errors.Is(err, ErrRecovery) {
		t.Fatal("legacy ack bypassed provider epoch", err)
	}
	if _, err := s.FinishSubmission(t.Context(), r, "made-up", "accepted"); !errors.Is(err, ErrRecovery) {
		t.Fatal("legacy finish bypassed provider epoch", err)
	}
	// Private store state must be safe even if wrapped into ordinary diagnostics.
	secret := preparation{token: "private-owner-canary"}
	if strings.Contains(fmt.Sprintf("%v %+v %#v", secret, secret, secret), secret.token) {
		t.Fatal("preparation formatter leaked authority")
	}
}
