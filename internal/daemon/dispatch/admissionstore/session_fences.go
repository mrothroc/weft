package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"github.com/google/uuid"
	"time"
	"wefthq.dev/weft/core/timefmt"
)

func sessionHash(session string) string { return digest([]byte(session)) }
func fenceSession(ctx context.Context, c *sql.Conn, r Record) error {
	if r.SessionRef == "" {
		return nil
	}
	var count int
	if err := c.QueryRowContext(ctx, "SELECT count(*) FROM dispatch_admissions WHERE session_ref=? AND run_id<>?", r.SessionRef, r.Run.RunID).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return ErrSessionAlreadyBound
	}
	_, err := c.ExecContext(ctx, "INSERT INTO dispatch_admission_session_fences VALUES(?,?,'journal') ON CONFLICT(session_hash) DO NOTHING", sessionHash(r.SessionRef), r.Run.RunID)
	return err
}
func (s *Store) GrantEffect(ctx context.Context, r Record, generation int64, kind string, command json.RawMessage) (e Effect, owner bool, err error) {
	if !json.Valid(command) {
		return e, false, ErrConflict
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		if err := current(ctx, c, r); err != nil {
			return err
		}
		v, err := loadSubmission(ctx, c, r)
		if err != nil {
			return err
		}
		if v.Provider != nil {
			return ErrRecovery
		}
		if v.Generation != generation || v.RecoveryID != "" {
			return ErrRecovery
		}
		if kind == "reopen" {
			if v.Sealed {
				return ErrRejected
			}
			if v.Outcome == "accepted" || v.Outcome == "unknown" {
				return ErrConflict
			}
			if err = checkSession(ctx, c, r.Key, r.SessionRef, r.Run.RunID); err != nil {
				return err
			}
		}
		if kind == "restore" || kind == "abandon" {
			if !v.Sealed || v.Outcome != "rejected" {
				return ErrConflict
			}
			if err = fenceSession(ctx, c, r); err != nil {
				return err
			}
		}
		if kind == "restore" && v.Effects["reopen"].State != "ack" {
			return ErrConflict
		}
		if kind == "abandon" && v.Effects["reopen"].State == "ack" && v.Effects["restore"].State != "ack" {
			return ErrConflict
		}
		if kind == "resolve" && v.Outcome != "accepted" {
			return ErrConflict
		}
		if kind != "reopen" && kind != "restore" && kind != "abandon" && kind != "resolve" {
			return ErrConflict
		}
		if prior, ok := v.Effects[kind]; ok {
			e = prior
			if e.Digest != digest(command) {
				return ErrConflict
			}
			if e.State == "ack" {
				return nil
			}
			return ErrRecovery
		}
		e = Effect{ID: uuid.NewString(), Digest: digest(command), Command: append([]byte(nil), command...), State: "intent", Generation: generation}
		v.Effects[kind] = e
		owner = true
		return saveSubmission(ctx, c, r, v)
	})
	return e, owner, err
}
func (s *Store) AckEffect(ctx context.Context, r Record, generation int64, kind, id string) error {
	return s.immediate(ctx, func(c *sql.Conn) error {
		if err := current(ctx, c, r); err != nil {
			return err
		}
		v, err := loadSubmission(ctx, c, r)
		if err != nil {
			return err
		}
		if v.Provider != nil {
			return ErrRecovery
		}
		if v.Generation != generation || v.RecoveryID != "" {
			return ErrRecovery
		}
		e, ok := v.Effects[kind]
		if !ok || e.ID != id || e.Generation != generation {
			return ErrConflict
		}
		e.State = "ack"
		e.Origin = "provider"
		e.AcknowledgedAt = timefmt.Format(time.Now())
		v.Effects[kind] = e
		return saveSubmission(ctx, c, r, v)
	})
}

// ReplaceRejected admits a new candidate only after every required acknowledgement.
func (s *Store) ReplaceRejected(ctx context.Context, old Record, candidate Candidate, mint func() string) (Record, bool, error) {
	if candidate.Key != old.Key || candidate.Digest != old.Digest || old.Kind != "redispatch" {
		return Record{}, false, ErrConflict
	}
	candidate.RetiringRun = old.Run.RunID
	return s.Resolve(ctx, candidate, mint)
}
