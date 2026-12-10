package poolstore

import (
	"context"
	"fmt"
	"strings"

	"wefthq.dev/weft/internal/daemon/fleetssh"
)

// committedSessionBatch bounds one statement's bound parameters (four per binding).
const committedSessionBatch = 500

// CommittedSessions reads the committed admission of each live channel's
// session, in the order given. It is read-only and sees only committed rows,
// so a caller that reconciles after an enrollment mutation returns observes
// that mutation. Each batch is one statement and therefore one snapshot.
func (s *Store) CommittedSessions(ctx context.Context, live []fleetssh.SessionBinding) ([]fleetssh.CommittedSession, error) {
	out := make([]fleetssh.CommittedSession, 0, len(live))
	for start := 0; start < len(live); start += committedSessionBatch {
		batch, err := s.committedSessionBatch(ctx, live[start:min(start+committedSessionBatch, len(live))])
		if err != nil {
			return nil, err
		}
		out = append(out, batch...)
	}
	return out, nil
}

func (s *Store) committedSessionBatch(ctx context.Context, live []fleetssh.SessionBinding) ([]fleetssh.CommittedSession, error) {
	if len(live) == 0 {
		return nil, nil
	}
	values := make([]string, len(live))
	args := make([]any, 0, 4*len(live))
	for i, b := range live {
		values[i] = "(?,?,?,?)"
		args = append(args, i, b.Project, b.EnrollmentID, b.Instance)
	}
	// One enrollment names one worker, so (project, enrollment, instance) matches
	// at most one session row.
	rows, err := s.db.QueryContext(ctx, `WITH live(ordinal,project_root,enrollment_id,session_instance) AS (VALUES `+
		strings.Join(values, ",")+`)
		SELECT live.ordinal, w.admission, e.state
		FROM live
		LEFT JOIN pool_workers w ON w.project_root=live.project_root
			AND w.enrollment_id=live.enrollment_id AND w.session_instance=live.session_instance
		LEFT JOIN pool_fleet_enrollments e ON e.project_root=w.project_root
			AND e.enrollment_id=w.enrollment_id AND e.worker_id=w.worker_id
		ORDER BY live.ordinal`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := make([]fleetssh.CommittedSession, 0, len(live))
	for rows.Next() {
		var ordinal int
		var admission, state *string
		if err := rows.Scan(&ordinal, &admission, &state); err != nil {
			return nil, err
		}
		if ordinal != len(out) || ordinal >= len(live) {
			return nil, fmt.Errorf("%w: committed session rows out of order", ErrInvalid)
		}
		committed := fleetssh.CommittedSession{Binding: live[ordinal]}
		if admission != nil && state != nil {
			committed.Known = true
			committed.EnrollmentRevoked = *state == "revoked"
			if committed.Admission, err = sessionAdmission(*admission); err != nil {
				return nil, err
			}
		}
		out = append(out, committed)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) != len(live) {
		return nil, fmt.Errorf("%w: committed session read returned %d rows for %d bindings", ErrInvalid, len(out), len(live))
	}
	return out, nil
}

func sessionAdmission(value string) (fleetssh.SessionAdmission, error) {
	switch admission := fleetssh.SessionAdmission(value); admission {
	case fleetssh.AdmissionOpen, fleetssh.AdmissionDraining, fleetssh.AdmissionFenced:
		return admission, nil
	default:
		return "", fmt.Errorf("%w: unknown session admission %q", ErrInvalid, value)
	}
}
