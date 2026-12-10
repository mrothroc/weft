package admissionstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
	"wefthq.dev/weft/internal/daemon/placement"
)

// ErrObservationConflict indicates a different receipt already occupies the run.
var ErrObservationConflict = errors.New("placement terminal observation conflict")

// PlacementTerminalObservation contains bounded facts from a validated receipt.
// DedupNamespaceID fences the write and is read back from the accepted submission.
type PlacementTerminalObservation struct {
	RunID            string
	Kind             executor.TerminalReportKind
	Attempt          uint64
	EventID          string
	Sequence         uint64
	ReceiptDigest    string
	ReportedResult   executor.ProviderResultClassification
	ProviderID       string
	DedupNamespaceID string
	ObservedAt       time.Time
}

// RecordPlacementTerminalObservation stores one settled report for an accepted
// run. A retry returns the original row, including its observation time.
func (s *Store) RecordPlacementTerminalObservation(ctx context.Context, r Record, obs PlacementTerminalObservation) (stored PlacementTerminalObservation, err error) {
	if !placement.Named(r.Run.Placement) || obs.RunID != r.Run.RunID || !validPlacementObservation(obs) {
		return stored, ErrConflict
	}
	err = s.immediate(ctx, func(c *sql.Conn) error {
		v, err := currentObservedSubmission(ctx, c, r)
		if err != nil {
			return err
		}
		if v.Namespace != obs.DedupNamespaceID {
			return ErrConflict
		}

		// Check the persisted snapshot, which the caller cannot substitute.
		var raw []byte
		if err := c.QueryRowContext(ctx, "SELECT frozen_request FROM dispatch_admissions WHERE run_id=?", r.Run.RunID).Scan(&raw); err != nil {
			return err
		}
		var frozen struct {
			ProviderID string
			Contract   daemonproto.PlacementProviderContractResult
		}
		if err := json.Unmarshal(raw, &frozen); err != nil {
			return err
		}
		if frozen.ProviderID != obs.ProviderID || frozen.Contract.DedupNamespaceID != obs.DedupNamespaceID {
			return ErrConflict
		}

		prior, found, err := readPlacementObservation(ctx, c, r.Run.RunID, v.Namespace)
		if err != nil {
			return err
		}
		if found {
			if prior.EventID != obs.EventID || prior.ReceiptDigest != obs.ReceiptDigest {
				return ErrObservationConflict
			}
			stored = prior
			return nil
		}
		_, err = c.ExecContext(ctx, `INSERT INTO dispatch_placement_terminal_observations
			(run_id,kind,attempt,event_id,sequence,receipt_digest,reported_result,provider_id,observed_at)
			VALUES(?,?,?,?,?,?,?,?,?)`, obs.RunID, obs.Kind, strconv.FormatUint(obs.Attempt, 10), obs.EventID,
			strconv.FormatUint(obs.Sequence, 10), obs.ReceiptDigest, obs.ReportedResult, obs.ProviderID, timefmt.Format(obs.ObservedAt))
		stored = obs
		stored.ObservedAt = obs.ObservedAt.Round(0).UTC()
		return err
	})
	if err != nil {
		return PlacementTerminalObservation{}, err
	}
	return stored, nil
}

// ReadPlacementTerminalObservation returns the stored report for the current
// accepted submission without modifying the journal.
func (s *Store) ReadPlacementTerminalObservation(ctx context.Context, r Record) (obs PlacementTerminalObservation, found bool, err error) {
	db, err := s.open(ctx, false)
	if err != nil {
		return obs, false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return obs, false, err
	}
	defer func() {
		if e := tx.Rollback(); !errors.Is(e, sql.ErrTxDone) {
			err = errors.Join(err, e)
		}
	}()
	v, err := currentObservedSubmission(ctx, tx, r)
	if err != nil {
		return obs, false, err
	}
	return readPlacementObservation(ctx, tx, r.Run.RunID, v.Namespace)
}

func currentObservedSubmission(ctx context.Context, c journalTransaction, r Record) (Submission, error) {
	if err := currentSubmission(ctx, c, r); err != nil {
		return Submission{}, err
	}
	v, err := loadSubmission(ctx, c, r)
	if err != nil {
		return v, err
	}
	if v.RecoveryID != "" || v.Generation != r.ObservedRecoveryGeneration {
		return v, ErrRecovery
	}
	if v.Sealed || v.Outcome != "accepted" || v.Named.WorkspaceState() != WorkspaceStaged {
		return v, ErrConflict
	}
	var accepted daemonproto.EnqueueResult
	if err := json.Unmarshal(v.Named.AcceptedResult, &accepted); err != nil {
		return v, err
	}
	if accepted.Status != "accepted" || accepted.RunAdmission.RunID != r.Run.RunID ||
		accepted.AdmissionKey != r.ProviderAdmissionKey || accepted.DedupNamespaceID != v.Namespace {
		return v, ErrConflict
	}
	return v, nil
}

func readPlacementObservation(ctx context.Context, c journalTransaction, runID, namespace string) (PlacementTerminalObservation, bool, error) {
	obs := PlacementTerminalObservation{RunID: runID, DedupNamespaceID: namespace}
	var at string
	err := c.QueryRowContext(ctx, `SELECT kind,attempt,event_id,sequence,receipt_digest,reported_result,provider_id,observed_at
		FROM dispatch_placement_terminal_observations WHERE run_id=?`, runID).Scan(&obs.Kind, &obs.Attempt, &obs.EventID,
		&obs.Sequence, &obs.ReceiptDigest, &obs.ReportedResult, &obs.ProviderID, &at)
	if errors.Is(err, sql.ErrNoRows) {
		return PlacementTerminalObservation{}, false, nil
	}
	if err != nil {
		return PlacementTerminalObservation{}, false, err
	}
	obs.ObservedAt, err = timefmt.Parse(at)
	return obs, err == nil, err
}

func validPlacementObservation(obs PlacementTerminalObservation) bool {
	switch obs.Kind {
	case executor.TerminalReportComplete:
		if obs.ReportedResult != "" && obs.ReportedResult != executor.ProviderResultExplicitEmpty && obs.ReportedResult != executor.ProviderResultOverSize {
			return false
		}
	case executor.TerminalReportFail, executor.TerminalReportEscalate:
		if obs.ReportedResult != "" {
			return false
		}
	default:
		return false
	}
	return daemonproto.ValidLifecycleID(obs.RunID) && daemonproto.ValidLifecycleID(obs.EventID) &&
		daemonproto.ValidLifecycleID(obs.ProviderID) && utf8.ValidString(obs.EventID) &&
		utf8.ValidString(obs.ProviderID) && !strings.ContainsFunc(obs.ProviderID, unicode.IsControl) &&
		daemonproto.ValidLifecycleID(obs.DedupNamespaceID) && daemonproto.ValidLifecycleDigest(obs.ReceiptDigest) &&
		obs.Attempt > 0 && obs.Sequence > 0 && !obs.ObservedAt.IsZero()
}
