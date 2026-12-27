// Package outcomefacts retains immutable neutral run evidence in daemon.db.
// It is not activated by construction or by any existing runtime composition.
package outcomefacts

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"time"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

var ErrConflict = errors.New("outside decision immutable evidence conflict")
var ErrNotFound = errors.New("outside decision evidence not found")

// Candidate is private frozen recovery data, not an authorized fact or ACK.
// It carries no bearer. Retention has no deletion/compaction API.
type Candidate struct {
	Event   executor.RunEvent `json:"event"`
	Payload json.RawMessage   `json:"payload"`
}
type Store struct{ path string }

func New(path string) *Store { return &Store{path: path} }

const schema = `CREATE TABLE IF NOT EXISTS outside_decision_candidates (
 event_id TEXT PRIMARY KEY,run_id TEXT NOT NULL,attempt INTEGER NOT NULL,
 candidate_json BLOB NOT NULL,UNIQUE(run_id,attempt));
CREATE TABLE IF NOT EXISTS outside_decision_facts (
 event_id TEXT PRIMARY KEY,run_id TEXT NOT NULL,attempt INTEGER NOT NULL,
 sequence INTEGER NOT NULL,kind TEXT NOT NULL,timestamp TEXT NOT NULL,
 event_json BLOB NOT NULL,evidence_json BLOB NOT NULL,
 UNIQUE(run_id,sequence),UNIQUE(run_id,attempt,kind));`

func (s *Store) open(ctx context.Context, create bool) (*sql.DB, error) {
	if !filepath.IsAbs(s.path) {
		return nil, errors.New("outside decision store requires absolute locator")
	}
	if !create {
		if _, err := os.Stat(s.path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, ErrNotFound
			}
			return nil, err
		}
	} else if err := os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
		return nil, err
	}
	if err := inboxschema.Probe(ctx, s.path, 0); err != nil {
		return nil, err
	}
	if create {
		file, err := os.OpenFile(s.path, os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, err
		}
		if err = file.Close(); err != nil {
			return nil, err
		}
	}
	mode := "rw"
	if create {
		mode = "rwc"
	}
	db, err := sql.Open("sqlite", sqliteuri.File(s.path, "mode="+mode))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if create {
		if err = write(ctx, db, func(conn *sql.Conn) error {
			_, e := conn.ExecContext(ctx, schema)
			return e
		}); err != nil {
			return nil, errors.Join(err, db.Close())
		}
	}
	return db, nil
}
func write(ctx context.Context, db *sql.DB, fn func(*sql.Conn) error) (err error) {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			_, e := conn.ExecContext(clean, "ROLLBACK")
			err = errors.Join(err, e)
		}
	}()
	if err = inboxschema.CheckCatalog(ctx, conn); err != nil {
		return err
	}
	if err = fn(conn); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "COMMIT")
	return err
}
func validateCandidate(c Candidate) (executor.OutsideDecisionSelection, daemonproto.OutsideDecisionSource, error) {
	e := c.Event
	p, err := executor.DecodeOutsideDecisionSelected(e.Payload)
	if err != nil {
		return p, daemonproto.OutsideDecisionSource{}, err
	}
	source, err := daemonproto.DecodeOutsideDecisionSource(p.SourceBinding)
	if err != nil {
		return p, source, err
	}
	run, attempt, generation := source.RunIdentity()
	digest, err := daemonproto.OutsideDecisionPublicationDigest(source, p.OutcomeID, e.EventID, c.Payload)
	if err != nil || digest != p.RequestDigest || source.Namespace() != p.ProviderNamespace || source.Entity() != p.EntityRef || e.Validate() != nil || e.Kind != executor.OutsideDecisionSelected || e.Stage != nil || e.RunID != run || e.Attempt != attempt || e.LeaseGeneration != generation || e.ArtifactRef != nil {
		return p, source, errors.New("outside decision candidate binding refused")
	}
	return p, source, nil
}
func canonical(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	// The public canonical profile retains numbers without float conversion.
	var value any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err = d.Decode(&value); err != nil {
		return nil, err
	}
	return json.Marshal(value)
}
func (s *Store) Stage(ctx context.Context, c Candidate) error {
	if _, _, err := validateCandidate(c); err != nil {
		return err
	}
	raw, err := canonical(c)
	if err != nil {
		return err
	}
	db, err := s.open(ctx, true)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	return write(ctx, db, func(conn *sql.Conn) error {
		var old []byte
		err := conn.QueryRowContext(ctx, "SELECT candidate_json FROM outside_decision_candidates WHERE event_id=? OR (run_id=? AND attempt=?)", c.Event.EventID, c.Event.RunID, c.Event.Attempt).Scan(&old)
		if err == nil {
			if string(old) == string(raw) {
				return nil
			}
			return ErrConflict
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		_, err = conn.ExecContext(ctx, "INSERT INTO outside_decision_candidates(event_id,run_id,attempt,candidate_json) VALUES(?,?,?,?)", c.Event.EventID, c.Event.RunID, c.Event.Attempt, raw)
		return err
	})
}
func (s *Store) candidate(ctx context.Context, id string) (Candidate, error) {
	var c Candidate
	db, err := s.open(ctx, false)
	if err != nil {
		return c, err
	}
	defer func() { _ = db.Close() }()
	var raw []byte
	if err = db.QueryRowContext(ctx, "SELECT candidate_json FROM outside_decision_candidates WHERE event_id=?", id).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return c, ErrNotFound
		}
		return c, err
	}
	err = json.Unmarshal(raw, &c)
	return c, err
}
func insertFact(ctx context.Context, conn *sql.Conn, event executor.RunEvent, evidence any) error {
	raw, err := canonical(event)
	if err != nil {
		return err
	}
	proof, err := canonical(evidence)
	if err != nil {
		return err
	}
	var old, oldProof []byte
	err = conn.QueryRowContext(ctx, "SELECT event_json,evidence_json FROM outside_decision_facts WHERE event_id=? OR (run_id=? AND sequence=?) OR (run_id=? AND attempt=? AND kind=?)", event.EventID, event.RunID, event.Sequence, event.RunID, event.Attempt, event.Kind).Scan(&old, &oldProof)
	if err == nil {
		if string(raw) == string(old) && string(proof) == string(oldProof) {
			return nil
		}
		return ErrConflict
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = conn.ExecContext(ctx, "INSERT INTO outside_decision_facts(event_id,run_id,attempt,sequence,kind,timestamp,event_json,evidence_json) VALUES(?,?,?,?,?,?,?,?)", event.EventID, event.RunID, event.Attempt, event.Sequence, event.Kind, timefmt.Format(event.Timestamp), raw, proof)
	return err
}
func (s *Store) Facts(ctx context.Context, run string) ([]executor.RunEvent, error) {
	events := []executor.RunEvent{}
	db, err := s.open(ctx, false)
	if errors.Is(err, ErrNotFound) {
		return events, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()
	var present int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='outside_decision_facts'").Scan(&present); err != nil {
		return nil, err
	}
	if present == 0 {
		return events, nil
	}
	rows, err := db.QueryContext(ctx, "SELECT event_json FROM outside_decision_facts WHERE run_id=? ORDER BY sequence", run)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var raw []byte
		var e executor.RunEvent
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err = json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}
		events = append(events, e)
	}
	return events, rows.Err()
}
