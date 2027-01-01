package admissionstore

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"strings"
	"time"
	"wefthq.dev/weft/core/timefmt"
)

type RecoverySelector struct{ Key, RunID, Scope string }
type RecoveryFact struct {
	ID     string `json:"id"`
	Digest string `json:"digest"`
	Result string `json:"result"`
}
type RecoveryEvidence struct {
	Version           int                     `json:"version"`
	RecoveryID        string                  `json:"recovery_id"`
	Generation        int64                   `json:"generation"`
	Plan              string                  `json:"plan"`
	Reason            string                  `json:"reason"`
	ProviderNamespace string                  `json:"provider_namespace"`
	Reference         string                  `json:"reference"`
	ClientsStopped    bool                    `json:"clients_stopped"`
	RequestsDrained   bool                    `json:"requests_drained"`
	SessionLive       bool                    `json:"session_live"`
	EscalationPending bool                    `json:"escalation_pending"`
	Effects           map[string]RecoveryFact `json:"effects"`
}
type AuditEvent struct {
	ID        string          `json:"id"`
	Actor     string          `json:"actor"`
	Action    string          `json:"action"`
	At        string          `json:"at"`
	Displayed json.RawMessage `json:"displayed"`
	Evidence  json.RawMessage `json:"evidence"`
}
type RecoveryView struct {
	RefusalHint      string                 `json:"refusal_hint,omitempty"`
	Record           Record                 `json:"record"`
	Submission       Submission             `json:"submission"`
	WorkspaceState   string                 `json:"workspace_state,omitempty"`
	Attempts         []SubmissionAttempt    `json:"attempts"`
	Plan             string                 `json:"plan"`
	Displayed        json.RawMessage        `json:"displayed"`
	Audit            []AuditEvent           `json:"audit"`
	ProviderFence    *ProviderFenceView     `json:"provider_fence,omitempty"`
	ProviderEvidence []ProviderEvidenceView `json:"provider_evidence,omitempty"`
}

func recoveryRecord(ctx context.Context, c *sql.Conn, sel RecoverySelector) (r Record, err error) {
	rows, err := c.QueryContext(ctx, "SELECT authority_scope,input_digest FROM dispatch_admissions WHERE operation_key=? AND run_id=?", sel.Key, sel.RunID)
	if err != nil {
		return r, err
	}
	var scope, d string
	count := 0
	for rows.Next() {
		var candidate string
		if err = rows.Scan(&candidate, &d); err != nil {
			break
		}
		if sel.Scope != "" && sel.Scope != candidate {
			continue
		}
		scope = candidate
		count++
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return r, err
	}
	if count == 0 {
		return r, ErrNotFound
	}
	if count != 1 {
		return r, ErrConflict
	}
	return readRecord(ctx, c, scope, sel.Key, d)
}
func recoveryView(ctx context.Context, c *sql.Conn, r Record) (view RecoveryView, err error) {
	view.Record = r
	view.Submission, err = loadSubmission(ctx, c, r)
	if err != nil {
		return view, err
	}
	view.WorkspaceState = view.Submission.Named.WorkspaceState()
	view.Attempts, err = readSubmissionAttempts(ctx, c, r.Run.RunID)
	if err != nil {
		return view, err
	}
	if view.Submission.Provider != nil {
		view.ProviderFence, view.ProviderEvidence, err = providerInspection(ctx, c, r)
		if err != nil {
			return view, err
		}
	}
	// Recovery controls and audit are deliberately excluded from the independently fenced plan.
	control := view.Submission.submissionControl
	control.Generation = 0
	control.RecoveryID = ""
	plan, _ := json.Marshal(struct {
		Record           Record
		Control          submissionControl
		Namespace        string
		Attempts         []SubmissionAttempt
		ProviderFence    *ProviderFenceView     `json:",omitempty"`
		ProviderEvidence []ProviderEvidenceView `json:",omitempty"`
	}{r, control, view.Submission.Namespace, view.Attempts, view.ProviderFence, view.ProviderEvidence})
	view.Plan = digest(plan)
	view.Displayed, err = json.Marshal(displayRecovery(view))
	if err != nil {
		return view, err
	}
	rows, err := c.QueryContext(ctx, "SELECT event_id,actor,action,occurred_at,displayed,evidence FROM dispatch_admission_recoveries WHERE run_id=? ORDER BY occurred_at,event_id", r.Run.RunID)
	if err != nil {
		return view, err
	}
	for rows.Next() {
		var a AuditEvent
		if err = rows.Scan(&a.ID, &a.Actor, &a.Action, &a.At, &a.Displayed, &a.Evidence); err != nil {
			break
		}
		a.Displayed = redactHistoricalRecoveryDisplay(a.Displayed)
		view.Audit = append(view.Audit, a)
	}
	return view, errors.Join(err, rows.Err(), rows.Close())
}
func appendAudit(ctx context.Context, c *sql.Conn, v *RecoveryView, actor, action string, evidence any) error {
	if strings.TrimSpace(actor) == "" {
		return errors.New("explicit operator actor required")
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return err
	}
	a := AuditEvent{ID: uuid.NewString(), Actor: actor, Action: action, At: timefmt.Format(time.Now()), Displayed: append([]byte(nil), v.Displayed...), Evidence: raw}
	if _, err = c.ExecContext(ctx, "INSERT INTO dispatch_admission_recoveries VALUES(?,?,?,?,?,?,?)", a.ID, v.Record.Run.RunID, a.Actor, a.Action, a.At, []byte(a.Displayed), raw); err != nil {
		return err
	}
	v.Audit = append(v.Audit, a)
	return nil
}
func (s *Store) recoveryTransaction(ctx context.Context, sel RecoverySelector, fn func(*sql.Conn, Record, *RecoveryView) error) (view RecoveryView, err error) {
	db, err := s.open(ctx, false)
	if err != nil {
		return view, err
	}
	if err = db.Close(); err != nil {
		return view, err
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		r, err := recoveryRecord(ctx, c, sel)
		if err != nil {
			return err
		}
		view, err = recoveryView(ctx, c, r)
		if err != nil {
			return err
		}
		return fn(c, r, &view)
	})
	return view, err
}
func (s *Store) InspectRecovery(ctx context.Context, sel RecoverySelector, actor string) (RecoveryView, error) {
	view, err := s.recoveryTransaction(ctx, sel, func(c *sql.Conn, _ Record, v *RecoveryView) error {
		if _, e := refusalLookup(ctx, c, v); e == nil {
			v.RefusalHint = "Use weft dispatch-recovery settle-refused with the same selector, --actor and --reason. The provider must confirm final refusal and no active session or lease."
		}
		return appendAudit(ctx, c, v, actor, "inspect", nil)
	})
	return publicRecoveryView(view), err
}

// recoverySnapshot resolves the persisted lock domain and captures all recovery
// facts in one read transaction. Close it before acquiring a file lock: a writer
// must never wait for a file owner that may itself need the SQLite writer.
func (s *Store) recoverySnapshot(ctx context.Context, sel RecoverySelector) (view RecoveryView, err error) {
	db, err := s.open(ctx, false)
	if err != nil {
		return view, err
	}
	err = func() (err error) {
		c, err := db.Conn(ctx)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, c.Close()) }()
		if _, err = c.ExecContext(ctx, "BEGIN"); err != nil {
			return err
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, rollback := c.ExecContext(cleanup, "ROLLBACK")
			err = errors.Join(err, rollback)
		}()
		r, err := recoveryRecord(ctx, c, sel)
		if err != nil {
			return err
		}
		view, err = recoveryView(ctx, c, r)
		return err
	}()
	err = errors.Join(err, db.Close())
	if err == nil && s.afterRecoveryRead != nil {
		s.afterRecoveryRead()
	}
	return view, err
}

// Compare the original request bytes alongside the displayed authority facts.
// Audit-only inspections may interleave without changing either observation.
func sameRecoverySnapshot(captured, current *RecoveryView) bool {
	return bytes.Equal(captured.Displayed, current.Displayed) &&
		bytes.Equal(captured.Record.FrozenRequest, current.Record.FrozenRequest) &&
		bytes.Equal(captured.Submission.Request, current.Submission.Request)
}

func recoveryEligible(v Submission) bool {
	uncertain := false
	for kind, e := range v.Effects {
		if e.State != "intent" {
			continue
		}
		uncertain = true
		switch kind {
		case "reopen":
			if v.Outcome != "" || v.Sealed {
				return false
			}
		case "restore", "abandon", "seal_rejected":
			if !v.Sealed || v.Outcome != "rejected" {
				return false
			}
		case "resolve":
			if v.Outcome != "accepted" {
				return false
			}
		default:
			return false
		}
	}
	return uncertain
}
func (s *Store) BeginRecovery(ctx context.Context, sel RecoverySelector, actor, plan string) (view RecoveryView, err error) {
	captured, err := s.recoverySnapshot(ctx, sel)
	if err != nil {
		return view, err
	}
	err = s.WithOccurrenceEffectLock(ctx, captured.Record, func() error {
		var inner error
		view, inner = s.recoveryTransaction(ctx, sel, func(c *sql.Conn, r Record, v *RecoveryView) error {
			if !sameRecoverySnapshot(&captured, v) {
				return ErrConflict
			}
			if v.Plan != plan || !recoveryEligible(v.Submission) {
				return ErrConflict
			}
			v.Submission.Generation++
			v.Submission.RecoveryID = uuid.NewString()
			if err := saveSubmission(ctx, c, r, v.Submission); err != nil {
				return err
			}
			updated, err := recoveryView(ctx, c, r)
			if err != nil {
				return err
			}
			*v = updated
			return appendAudit(ctx, c, v, actor, "begin", nil)
		})
		return inner
	})
	return publicRecoveryView(view), err
}
func (s *Store) CompleteRecovery(ctx context.Context, sel RecoverySelector, actor string, evidence RecoveryEvidence) (view RecoveryView, err error) {
	captured, err := s.recoverySnapshot(ctx, sel)
	if err != nil {
		return view, err
	}
	err = s.WithOccurrenceEffectLock(ctx, captured.Record, func() error {
		var inner error
		view, inner = s.recoveryTransaction(ctx, sel, func(c *sql.Conn, r Record, v *RecoveryView) error {
			if !sameRecoverySnapshot(&captured, v) {
				return ErrConflict
			}
			if evidence.Version != 1 && evidence.Version != 2 {
				return ErrConflict
			}
			if v.Submission.RecoveryID == "" && evidence.RecoveryID != "" && evidence.Generation == v.Submission.Generation {
				raw, e := json.Marshal(evidence)
				if e != nil {
					return e
				}
				for _, audit := range v.Audit {
					if audit.Action == "complete" && string(audit.Evidence) == string(raw) {
						return appendAudit(ctx, c, v, actor, "complete", evidence)
					}
				}
			}
			if evidence.RecoveryID == "" || evidence.RecoveryID != v.Submission.RecoveryID || evidence.Generation != v.Submission.Generation {
				return ErrRecovery
			}
			if evidence.Plan != v.Plan || !recoveryEligible(v.Submission) || !evidence.ClientsStopped || !evidence.RequestsDrained || strings.TrimSpace(evidence.Reference) == "" || strings.TrimSpace(evidence.Reason) == "" || evidence.ProviderNamespace != v.Submission.Namespace {
				return ErrConflict
			}
			if evidence.Version == 2 {
				if err := resumeSettlementRecovery(v, evidence); err != nil {
					return err
				}
				if err := saveSubmission(ctx, c, r, v.Submission); err != nil {
					return err
				}
				updated, err := recoveryView(ctx, c, r)
				if err != nil {
					return err
				}
				*v = updated
				return appendAudit(ctx, c, v, actor, "complete", evidence)
			}
			for kind, f := range evidence.Effects {
				e, ok := v.Submission.Effects[kind]
				if !ok || e.State != "intent" || e.ID != f.ID || e.Digest != f.Digest {
					return ErrConflict
				}
				if e.Origin == ProviderSettlementOrigin {
					return ErrConflict
				}
				switch f.Result {
				case "applied":
					if kind == "reopen" && r.SessionRef != "" && !evidence.SessionLive {
						return ErrConflict
					}
					if kind == "restore" && !evidence.EscalationPending {
						return ErrConflict
					}
					e.State = "ack"
					e.Origin = "operator"
					e.AcknowledgedAt = timefmt.Format(time.Now())
					v.Submission.Effects[kind] = e
				case "not_applied":
					delete(v.Submission.Effects, kind)
				default:
					return ErrConflict
				}
			}
			if !recoveryEligible(v.Submission) {
				v.Submission.RecoveryID = ""
			}
			if err := saveSubmission(ctx, c, r, v.Submission); err != nil {
				return err
			}
			updated, err := recoveryView(ctx, c, r)
			if err != nil {
				return err
			}
			*v = updated
			return appendAudit(ctx, c, v, actor, "complete", evidence)
		})
		return inner
	})
	return publicRecoveryView(view), err
}
