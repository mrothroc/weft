package admissionstore

import (
	"context"
	"database/sql"
	"errors"
)

// SubmissionAttempt is immutable invocation identity plus its recorded outcome.
type SubmissionAttempt struct {
	Token         string `json:"token"`
	RunID         string `json:"run_id"`
	RequestDigest string `json:"request_digest"`
	Outcome       string `json:"outcome"`
}

func readSubmissionAttempts(ctx context.Context, c *sql.Conn, run string) ([]SubmissionAttempt, error) {
	attempts := []SubmissionAttempt{}
	rows, err := c.QueryContext(ctx, "SELECT token,run_id,request_digest,outcome FROM dispatch_enqueue_attempts WHERE run_id=? ORDER BY token", run)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var a SubmissionAttempt
		if err = rows.Scan(&a.Token, &a.RunID, &a.RequestDigest, &a.Outcome); err != nil {
			break
		}
		attempts = append(attempts, a)
	}
	return attempts, errors.Join(err, rows.Err(), rows.Close())
}
