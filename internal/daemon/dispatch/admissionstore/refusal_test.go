package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

func unknownRefusalFixture(t *testing.T) (*Store, Record, RecoverySelector) {
	t.Helper()
	s, r := publishedPreparation(t)
	e := receiptEpoch(t, s, r)
	a, _, err := s.BeginGuardedSubmission(t.Context(), r, e, DedupContract, "provider-ns", time.Now(), guardedJournalBuild(t, r, e))
	if err != nil {
		t.Fatal(err)
	}
	v, err := s.FinishGuardedSubmission(t.Context(), r, e, a.Token, "unknown")
	if err != nil || v.Sealed || v.Outcome != "unknown" || len(v.Effects) != 0 {
		t.Fatal(err, v)
	}
	return New(s.path), r, RecoverySelector{Key: r.Key, RunID: r.Run.RunID}
}

func TestSettleRefusedEmptyUnknownOccurrence(t *testing.T) {
	s, _, sel := unknownRefusalFixture(t)
	ctx := t.Context()
	v, err := s.InspectRecovery(ctx, sel, "operator")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.BeginRecovery(ctx, sel, "operator", v.Plan); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	if _, err = s.CompleteRecovery(ctx, sel, "operator", RecoveryEvidence{Version: 1}); !errors.Is(err, ErrRecovery) {
		t.Fatal(err)
	}
	b, _ := json.Marshal(v)
	if !strings.Contains(string(b), "settle-refused") {
		t.Fatal("inspect missing settle-refused")
	}
	done, err := s.SettleRefused(ctx, sel, "operator", "close incident", refusalReply(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(done.Audit) != 2 || done.RefusalHint != "" || done.Submission.Generation != v.Submission.Generation+1 || !reflect.DeepEqual(v.Attempts, done.Attempts) {
		t.Fatal("incorrect recovery result")
	}
	event := done.Audit[1]
	var evidence refusalAudit
	if json.Unmarshal(event.Evidence, &evidence) != nil || event.Actor != "operator" || event.Action != "complete" || evidence.Operation != "settle-refused" || evidence.Reason != "close incident" || evidence.DecisionDigest != digest([]byte("decision")) || evidence.Decision != "refused" || evidence.Plan != v.Plan {
		t.Fatalf("missing proof %s", event.Evidence)
	}
	state, err := New(s.path).ReadSubmission(ctx, v.Record)
	if err != nil || state.Outcome != "rejected" || !state.Sealed || state.RefusalDigest != evidence.DecisionDigest || len(state.Effects) != 0 {
		t.Fatal(err, state)
	}
	if _, err = s.SettleRefused(ctx, sel, "operator", "again", refusalReply(nil)); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	r := v.Record
	r.ObservedRecoveryGeneration = state.Generation
	if _, err = s.BeginProviderEpoch(ctx, r); !errors.Is(err, ErrRejected) {
		t.Fatal(err)
	}
}

func refusalReply(change func(*daemonproto.DispatchRefusalReadResult)) RefusalReader {
	return func(_ context.Context, _ Record, p daemonproto.DispatchRefusalReadParams) (json.RawMessage, func() error, error) {
		proof := daemonproto.DispatchRefusalReadResult{Identity: p, Decision: "refused", DecisionDigest: digest([]byte("decision")), FinalForOccurrence: true, Session: "inactive", Lease: "inactive"}
		if change != nil {
			change(&proof)
		}
		raw, err := json.Marshal(proof)
		return raw, func() error { return nil }, err
	}
}

func TestSettleRefusedRefusesActiveOrUnprovenOccurrence(t *testing.T) {
	for name, change := range map[string]func(*daemonproto.DispatchRefusalReadResult){
		"unknown": func(p *daemonproto.DispatchRefusalReadResult) {
			p.Decision = "unknown"
			p.DecisionDigest = ""
			p.FinalForOccurrence = false
		},
		"active session":  func(p *daemonproto.DispatchRefusalReadResult) { p.Session = "active" },
		"active lease":    func(p *daemonproto.DispatchRefusalReadResult) { p.Lease = "active" },
		"unknown lease":   func(p *daemonproto.DispatchRefusalReadResult) { p.Lease = "unknown" },
		"unknown session": func(p *daemonproto.DispatchRefusalReadResult) { p.Session = "unknown" },
		"single send":     func(p *daemonproto.DispatchRefusalReadResult) { p.FinalForOccurrence = false },
		"other namespace": func(p *daemonproto.DispatchRefusalReadResult) { p.Identity.Namespace = "other" },
		"other key":       func(p *daemonproto.DispatchRefusalReadResult) { p.Identity.ProviderAdmissionKey = "other" },
		"other run":       func(p *daemonproto.DispatchRefusalReadResult) { p.Identity.RunID = "other" },
		"other request":   func(p *daemonproto.DispatchRefusalReadResult) { p.Identity.RequestDigest = digest([]byte("other")) },
	} {
		t.Run(name, func(t *testing.T) {
			s, _, sel := unknownRefusalFixture(t)
			assertRefusalUnchanged(t, s, sel, refusalReply(change))
		})
	}
}

func assertRefusalUnchanged(t *testing.T, s *Store, sel RecoverySelector, read RefusalReader) {
	t.Helper()
	before, err := s.recoverySnapshot(t.Context(), sel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SettleRefused(t.Context(), sel, "operator", "incident", read); err == nil {
		t.Fatal("unsafe settlement")
	}
	after, err := New(s.path).recoverySnapshot(t.Context(), sel)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("journal changed", err)
	}
}

func TestSettleRefusedLocalVetoBeforeQuery(t *testing.T) {
	for name, change := range map[string]func(*Submission){
		"ack":      func(v *Submission) { v.Effects["abandon"] = Effect{State: "ack"} },
		"intent":   func(v *Submission) { v.Effects["abandon"] = Effect{State: "intent"} },
		"sealed":   func(v *Submission) { v.Sealed = true },
		"accepted": func(v *Submission) { v.Outcome = "accepted" },
		"recovery": func(v *Submission) { v.RecoveryID = "open" },
	} {
		t.Run(name, func(t *testing.T) {
			s, r, sel := unknownRefusalFixture(t)
			ctx := t.Context()
			err := s.immediate(ctx, func(c *sql.Conn) error {
				v, err := loadSubmission(ctx, c, r)
				if err != nil {
					return err
				}
				change(&v)
				return saveSubmission(ctx, c, r, v)
			})
			if err != nil {
				t.Fatal(err)
			}
			inspected, err := s.InspectRecovery(ctx, sel, "operator")
			if err != nil || inspected.RefusalHint != "" {
				t.Fatal("ineligible hint", err)
			}
			assertRefusalUnchanged(t, s, sel, refusalReply(func(*daemonproto.DispatchRefusalReadResult) { t.Fatal("queried provider despite local veto") }))
		})
	}
}

func TestSettleRefusedLostBinding(t *testing.T) {
	s, _, sel := unknownRefusalFixture(t)
	assertRefusalUnchanged(t, s, sel, func(ctx context.Context, r Record, p daemonproto.DispatchRefusalReadParams) (json.RawMessage, func() error, error) {
		raw, _, err := refusalReply(nil)(ctx, r, p)
		return raw, func() error { return errors.New("owner changed") }, err
	})
}

func TestSettleRefusedAuditRollback(t *testing.T) {
	s, _, sel := unknownRefusalFixture(t)
	db, err := s.open(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if _, err = db.Exec("CREATE TRIGGER deny_completion BEFORE INSERT ON dispatch_admission_recoveries BEGIN SELECT RAISE(ABORT,'audit denied'); END"); err != nil {
		t.Fatal(err)
	}
	assertRefusalUnchanged(t, s, sel, refusalReply(nil))
	if _, err = db.Exec("DROP TRIGGER deny_completion"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SettleRefused(t.Context(), sel, "operator", "retry", refusalReply(nil)); err != nil {
		t.Fatal(err)
	}
}

func TestSettleRefusedRechecksEpochAfterProviderRead(t *testing.T) {
	s, r, sel := unknownRefusalFixture(t)
	read := refusalReply(func(*daemonproto.DispatchRefusalReadResult) { receiptEpoch(t, New(s.path), r) })
	if _, err := s.SettleRefused(t.Context(), sel, "actor", "stale", read); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	v, err := s.recoverySnapshot(t.Context(), sel)
	if err != nil || v.Submission.Sealed || v.Submission.Outcome != "unknown" || len(v.Audit) != 0 {
		t.Fatal(err)
	}
}
