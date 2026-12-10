package admissionstore

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
)

const submissionSchemaVersion = "1"

const submissionSchema = `
CREATE TABLE IF NOT EXISTS dispatch_enqueue_submissions (
 run_id TEXT PRIMARY KEY, authority_scope TEXT NOT NULL, operation_key TEXT NOT NULL,
 operation_kind TEXT NOT NULL, input_digest TEXT NOT NULL, session_ref TEXT NOT NULL,
 provider_admission_key TEXT NOT NULL, contract TEXT NOT NULL DEFAULT '',
 namespace TEXT NOT NULL DEFAULT '', namespace_mode TEXT NOT NULL DEFAULT '',
 request BLOB, state BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS dispatch_enqueue_attempts (
 token TEXT PRIMARY KEY, run_id TEXT NOT NULL, request_digest TEXT NOT NULL,
 outcome TEXT NOT NULL CHECK(outcome IN ('pending','unknown','accepted','rejected'))
);
CREATE INDEX IF NOT EXISTS dispatch_enqueue_attempts_run ON dispatch_enqueue_attempts(run_id);
CREATE TABLE IF NOT EXISTS dispatch_admission_session_fences (
 session_hash TEXT PRIMARY KEY, retiring_run TEXT NOT NULL, source TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS dispatch_admission_recoveries (
 event_id TEXT PRIMARY KEY, run_id TEXT NOT NULL, actor TEXT NOT NULL,
 action TEXT NOT NULL CHECK(action IN ('inspect','begin','complete')),
 occurred_at TEXT NOT NULL, displayed BLOB NOT NULL, evidence BLOB
);
CREATE INDEX IF NOT EXISTS dispatch_admission_recoveries_run ON dispatch_admission_recoveries(run_id,occurred_at,event_id);
`

func initializeSubmissions(ctx context.Context, c *sql.Conn) error {
	var version string
	err := c.QueryRowContext(ctx, "SELECT value FROM _dispatch_admission_meta WHERE key='submission_schema_version'").Scan(&version)
	if err == nil {
		if version != submissionSchemaVersion {
			return fmt.Errorf("unsupported submission schema %q", version)
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err = c.ExecContext(ctx, submissionSchema); err != nil {
		return err
	}
	rows, err := c.QueryContext(ctx, "SELECT key,value FROM _dispatch_admission_meta WHERE key LIKE 'retired_session:%'")
	if err != nil {
		return err
	}
	type marker struct{ key, run string }
	var markers []marker
	for rows.Next() {
		var m marker
		if err = rows.Scan(&m.key, &m.run); err != nil {
			break
		}
		hash := strings.TrimPrefix(m.key, "retired_session:v1:")
		decoded, e := hex.DecodeString(hash)
		if e != nil || len(decoded) != 32 || m.run == "" || hash == m.key {
			err = errors.New("malformed retired session marker")
			break
		}
		markers = append(markers, m)
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return err
	}
	for _, m := range markers {
		if _, err = c.ExecContext(ctx, "INSERT INTO dispatch_admission_session_fences VALUES(?,?,?)", strings.TrimPrefix(m.key, "retired_session:v1:"), m.run, "c9"); err != nil {
			return err
		}
		if _, err = c.ExecContext(ctx, "DELETE FROM _dispatch_admission_meta WHERE key=? AND value=?", m.key, m.run); err != nil {
			return err
		}
	}
	_, err = c.ExecContext(ctx, "INSERT INTO _dispatch_admission_meta VALUES('submission_schema_version',?)", submissionSchemaVersion)
	return err
}
