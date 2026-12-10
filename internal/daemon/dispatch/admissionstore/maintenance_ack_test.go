package admissionstore

import (
	"context"
	"database/sql"
	"errors"
	"testing"

	"wefthq.dev/weft/internal/sqliteguard"
)

func TestAdmissionMaintenanceBorrowedAcknowledgment(t *testing.T) {
	for _, replay := range []bool{false, true} {
		name := "new-effect"
		if replay {
			name = "exact-replay"
		}
		t.Run(name, func(t *testing.T) {
			s, r, history, esc, epoch := acceptedResolutionFixture(t)
			effect, _, e := s.GrantAtomicResolution(t.Context(), r, epoch, esc.ID, "answer", "actor")
			if e != nil {
				t.Fatal(e)
			}
			if replay {
				if _, e = history.ResolveEscalationAndAcknowledge(t.Context(), esc.ID, "answer", "actor", func(ctx context.Context, tx *sql.Tx) error {
					return s.AckEffectInTx(ctx, tx, r, epoch, effect.ID, effect.Digest)
				}); e != nil {
					t.Fatal("unfenced original acknowledgement", e)
				}
			}
			db, e := sql.Open("sqlite", s.path)
			if e != nil {
				t.Fatal(e)
			}
			defer func() {
				if e := db.Close(); e != nil {
					t.Error(e)
				}
			}()
			var before string
			if e = db.QueryRow(`SELECT state FROM dispatch_enqueue_submissions WHERE run_id=?`, r.Run.RunID).Scan(&before); e != nil {
				t.Fatal(e)
			}
			admissionMaintenance(t, s)
			// Borrow an independent, unguarded driver transaction so the history
			// owner's earlier trigger cannot mask a missing acknowledgment fence.
			tx, e := db.BeginTx(t.Context(), nil)
			if e != nil {
				t.Fatal(e)
			}
			e = s.AckEffectInTx(t.Context(), tx, r, epoch, effect.ID, effect.Digest)
			var blocked *sqliteguard.MaintenanceError
			refused := errors.As(e, &blocked) && blocked.SessionID == "maintenance-session"
			if rollback := tx.Rollback(); rollback != nil {
				t.Fatal(rollback)
			}
			if !refused {
				t.Fatalf("borrowed acknowledgment escaped maintenance: %v", e)
			}
			var after string
			if e = db.QueryRow(`SELECT state FROM dispatch_enqueue_submissions WHERE run_id=?`, r.Run.RunID).Scan(&after); e != nil || after != before {
				t.Fatal("borrowed refusal changed original evidence", e)
			}
		})
	}
}
