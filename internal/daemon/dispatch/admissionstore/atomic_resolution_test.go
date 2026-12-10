package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation"
)

type atomicJournalPort interface {
	GrantAtomicResolution(context.Context, Record, daemonproto.DispatchLifecycleReadParams, string, string, string) (Effect, bool, error)
	AckEffectInTx(context.Context, *sql.Tx, Record, daemonproto.DispatchLifecycleReadParams, string, string) error
	CheckDatabasePath(string) error
}

func atomicJournal(t *testing.T, s *Store) atomicJournalPort {
	t.Helper()
	p, ok := any(s).(atomicJournalPort)
	if !ok {
		t.Fatal("missing fenced atomic journal settlement")
	}
	return p
}

func acceptedResolutionFixture(t *testing.T) (*Store, Record, *escalation.Store, *escalation.Escalation, daemonproto.DispatchLifecycleReadParams) {
	t.Helper()
	s := New(filepath.Join(t.TempDir(), "daemon.db"))
	es, err := escalation.NewStore(s.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := es.Close(); err != nil {
			t.Error(err)
		}
	})
	esc, err := es.CreateEscalation(t.Context(), &escalation.Escalation{TaskID: "task", Question: "pending"})
	if err != nil {
		t.Fatal(err)
	}
	c := candidate()
	c.Kind = "redispatch"
	c.Digest = digest([]byte("atomic-resolution-input"))
	c.SessionRef = "reserved-session"
	request, err := daemonproto.DecodeWorkSessionReserveParams(prepRequest(t, "resolve-prep"))
	if err != nil {
		t.Fatal(err)
	}
	request.Begin.ExecutionSource = "redispatch"
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PrepareSession(t.Context(), c.Scope, c.Kind, c.Key, c.Digest, raw, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err = s.RecordReservation(t.Context(), request.PreparationID, prepGrant(t, request.PreparationID), time.Now()); err != nil {
		t.Fatal(err)
	}
	r, _, err := s.PublishPreparation(t.Context(), c, request.PreparationID, esc.ID, func() string { return "accepted-run" })
	if err != nil {
		t.Fatal(err)
	}
	open, err := s.BeginProviderEpoch(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	read, err := s.RecordProviderHandle(t.Context(), r, open, epochResponse(t, open))
	if err != nil {
		t.Fatal(err)
	}
	// Isolate the local settlement boundary from provider acceptance. The real
	// acceptance reconciliation path must provide this aggregate before use.
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		v, e := loadSubmission(t.Context(), c, r)
		if e != nil {
			return e
		}
		v.Outcome = "accepted"
		return saveSubmission(t.Context(), c, r, v)
	}); err != nil {
		t.Fatal(err)
	}
	return s, r, es, esc, read
}

func TestAtomicJournalResolutionCommitRollbackAndReplay(t *testing.T) {
	s, r, es, esc, epoch := acceptedResolutionFixture(t)
	p := atomicJournal(t, s)
	e, own, err := p.GrantAtomicResolution(t.Context(), r, epoch, esc.ID, "answer", "daemon:redispatch")
	if err != nil || !own {
		t.Fatal("could not freeze local effect", err)
	}
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		_, e := c.ExecContext(t.Context(), `CREATE TRIGGER reject_atomic_ack BEFORE UPDATE ON dispatch_enqueue_submissions BEGIN SELECT RAISE(ABORT,'injected ack failure'); END;`)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	settle := func(ctx context.Context, tx *sql.Tx) error { return p.AckEffectInTx(ctx, tx, r, epoch, e.ID, e.Digest) }
	if _, err = es.ResolveEscalationAndAcknowledge(t.Context(), esc.ID, "answer", "daemon:redispatch", settle); err == nil {
		t.Fatal("journal failure did not abort resolution")
	}
	got, err := es.GetEscalation(t.Context(), esc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ResolvedAt != nil {
		t.Fatal("escalation escaped journal rollback")
	}
	v, err := s.ReadSubmission(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if v.Effects["resolve"].State != "intent" {
		t.Fatal("ack escaped rollback")
	}
	if err = s.immediate(t.Context(), func(c *sql.Conn) error {
		_, e := c.ExecContext(t.Context(), "DROP TRIGGER reject_atomic_ack")
		return e
	}); err != nil {
		t.Fatal(err)
	}
	first, err := es.ResolveEscalationAndAcknowledge(t.Context(), esc.ID, "answer", "daemon:redispatch", settle)
	if err != nil {
		t.Fatal(err)
	}
	second, err := es.ResolveEscalationAndAcknowledge(t.Context(), esc.ID, "answer", "daemon:redispatch", settle)
	if err != nil {
		t.Fatal("committed retry failed", err)
	}
	v, err = s.ReadSubmission(t.Context(), r)
	if err != nil {
		t.Fatal(err)
	}
	if v.Effects["resolve"].State != "ack" || first.ResolvedAt == nil || second.ResolvedAt == nil || !first.ResolvedAt.Equal(*second.ResolvedAt) {
		t.Fatal("resolution and exact ack did not co-commit")
	}
	if _, own, err = p.GrantAtomicResolution(t.Context(), r, epoch, esc.ID, "answer", "daemon:redispatch"); err != nil || own {
		t.Fatal("acknowledged effect reacquired", err)
	}
	if _, _, err = p.GrantAtomicResolution(t.Context(), r, epoch, esc.ID, "changed", "daemon:redispatch"); !errors.Is(err, ErrConflict) {
		t.Fatal("changed frozen resolution admitted", err)
	}
}

func TestAtomicJournalResolutionFencesAndDatabaseIdentity(t *testing.T) {
	for _, change := range []string{"epoch", "claim", "recovery_generation", "recovery_id", "effect_id", "digest", "database", "legacy_intent"} {
		t.Run(change, func(t *testing.T) {
			s, r, es, esc, epoch := acceptedResolutionFixture(t)
			p := atomicJournal(t, s)
			e, _, err := p.GrantAtomicResolution(t.Context(), r, epoch, esc.ID, "answer", "actor")
			if err != nil {
				t.Fatal(err)
			}
			target := es
			switch change {
			case "epoch":
				err = s.immediate(t.Context(), func(c *sql.Conn) error {
					_, e := c.ExecContext(t.Context(), "UPDATE dispatch_provider_handles SET generation=generation+1")
					return e
				})
			case "claim":
				err = s.immediate(t.Context(), func(c *sql.Conn) error {
					_, e := c.ExecContext(t.Context(), "UPDATE dispatch_provider_handles SET claim_id='successor'")
					return e
				})
			case "recovery_generation", "recovery_id":
				err = s.immediate(t.Context(), func(c *sql.Conn) error {
					v, e := loadSubmission(t.Context(), c, r)
					if e != nil {
						return e
					}
					if change == "recovery_generation" {
						v.Generation++
					} else {
						v.RecoveryID = "operator"
					}
					return saveSubmission(t.Context(), c, r, v)
				})
			case "effect_id":
				e.ID = "wrong-effect"
			case "digest":
				e.Digest = digest([]byte("wrong"))
			case "legacy_intent":
				err = s.immediate(t.Context(), func(c *sql.Conn) error {
					v, e := loadSubmission(t.Context(), c, r)
					if e != nil {
						return e
					}
					old := v.Effects["resolve"]
					old.Origin = "legacy"
					v.Effects["resolve"] = old
					return saveSubmission(t.Context(), c, r, v)
				})
			case "database":
				// A consistent clone isolates physical database validation from
				// missing-table or identity checks. It is never a supported fork.
				path := filepath.Join(t.TempDir(), "daemon.db")
				var db *sql.DB
				db, err = s.open(t.Context(), false)
				if err == nil {
					_, err = db.ExecContext(t.Context(), "VACUUM INTO ?", path)
					err = errors.Join(err, db.Close())
				}
				if err == nil {
					target, err = escalation.NewStore(path)
				}
				if err == nil {
					t.Cleanup(func() {
						if e := target.Close(); e != nil {
							t.Error(e)
						}
					})
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, err = target.ResolveEscalationAndAcknowledge(t.Context(), esc.ID, "answer", "actor", func(ctx context.Context, tx *sql.Tx) error { return p.AckEffectInTx(ctx, tx, r, epoch, e.ID, e.Digest) }); err == nil {
				t.Fatal("unfenced atomic resolution admitted")
			}
			got, err := target.GetEscalation(t.Context(), esc.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.ResolvedAt != nil {
				t.Fatal("refused settlement changed escalation")
			}
		})
	}
}
