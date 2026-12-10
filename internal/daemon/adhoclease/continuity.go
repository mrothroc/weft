package adhoclease

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"wefthq.dev/weft/internal/daemon/escalation"

	"wefthq.dev/weft/core/plugin/daemonproto"
)

const continuityPreimageLimit = 2 << 10
const continuityRecordLimit = 8 << 10

type continuitySummary struct {
	Version int    `json:"version"`
	ID      string `json:"transition_id"`
	Kind    string `json:"transition_kind"`
	Subject string `json:"subject_digest"`
	Input   string `json:"input_digest"`
	Outcome string `json:"outcome_digest"`
}
type continuityHead struct {
	Version          int               `json:"version"`
	AnchorID         string            `json:"anchor_id"`
	IssuerDigest     string            `json:"issuer_identity_digest"`
	AttachmentDigest string            `json:"attachment_digest"`
	Sequence         uint64            `json:"sequence"`
	Previous         string            `json:"previous_checkpoint_digest"`
	TransitionDigest string            `json:"transition_digest"`
	Summary          continuitySummary `json:"summary"`
	Digest           string            `json:"checkpoint_digest"`
}
type continuityRecord struct {
	Version int             `json:"version"`
	State   string          `json:"state"`
	Head    continuityHead  `json:"head"`
	Target  *continuityHead `json:"target,omitempty"`
}

// Continuity is a host-only rollback witness. It holds no provider or domain
// state and never reconstructs a checkpoint by scanning historical rows.
type Continuity struct {
	owner                                                 *Store // bound during opening; immutable once published
	db                                                    *sql.DB
	issuer                                                string
	requireProvenance                                     bool
	directory, attachment, issuerDigest, attachmentDigest string
	directoryIdentity, databaseIdentity                   os.FileInfo
	// Private durability fault port; production leaves it nil. Tests inject
	// failures at actual I/O and commit boundaries, never simulated ledgers.
	checkpoint func(string) error
}

func (w *Continuity) boundary(stage string) error {
	if w.checkpoint != nil {
		return w.checkpoint(stage)
	}
	return nil
}

type authorityRecoveryError struct{ kind string }

func (e *authorityRecoveryError) Error() string {
	return "ad hoc authority recovery required: " + e.kind
}
func (e *authorityRecoveryError) Unwrap() error                   { return daemonproto.AdhocReferenceFailure(e.kind) }
func (*authorityRecoveryError) TaskBindingRecoveryRequired() bool { return true }
func continuityFailure() error {
	return &authorityRecoveryError{kind: "adhoc_reference_journal_rollback"}
}

// authorityAbsentFailure names a missing authority path, which is a provisioning
// state and never evidence of a continuity rollback.
func authorityAbsentFailure() error {
	return &authorityRecoveryError{kind: "adhoc_issuer_authority_absent"}
}

// authorityUnsafeFailure names a present but unusable authority path (not a
// private owner-only directory or not a regular file).
func authorityUnsafeFailure() error {
	return &authorityRecoveryError{kind: "adhoc_issuer_authority_unsafe"}
}

// authorityPathFailure classifies a failed authority path inspection: a missing
// path names the absent authority root, any other failure is a safety refusal.
func authorityPathFailure(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return authorityAbsentFailure()
	}
	return authorityUnsafeFailure()
}

func randomReference() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}
func boundedContinuityDigest(v any) (string, error) {
	raw, err := json.Marshal(v)
	if err != nil || len(raw) > continuityPreimageLimit {
		return "", continuityFailure()
	}
	return daemonproto.DispatchRequestDigest(raw)
}
func digestContinuityHead(h continuityHead) (string, error) {
	h.Digest = ""
	// The summary is separately digested; hashing history or payloads here would
	// make acknowledgement recovery depend on accumulated journal size.
	return boundedContinuityDigest(struct {
		Version    int    `json:"version"`
		AnchorID   string `json:"anchor_id"`
		Issuer     string `json:"issuer_identity_digest"`
		Attachment string `json:"attachment_digest"`
		Sequence   uint64 `json:"sequence"`
		Previous   string `json:"previous_checkpoint_digest"`
		Transition string `json:"transition_digest"`
	}{h.Version, h.AnchorID, h.IssuerDigest, h.AttachmentDigest, h.Sequence, h.Previous, h.TransitionDigest})
}
func (w *Continuity) next(previous continuityHead, kind string) (continuityHead, error) {
	if previous.Sequence == math.MaxUint64 || len(kind) == 0 || len(kind) > 64 {
		return continuityHead{}, continuityFailure()
	}
	id, err := randomReference()
	if err != nil {
		return continuityHead{}, err
	}
	h := previous
	h.Sequence++
	h.Previous = previous.Digest
	h.Summary = continuitySummary{Version: 1, ID: id, Kind: kind, Subject: w.attachmentDigest}
	h.TransitionDigest, err = boundedContinuityDigest(h.Summary)
	if err != nil {
		return h, err
	}
	h.Digest, err = digestContinuityHead(h)
	return h, err
}

// OpenContinuity requires an independently retained directory. Existing DB
// metadata or an existing witness can never enroll the missing other half.
type continuityEnrollment struct {
	Anchor, Kind, Input string
	Commit              func(*sql.Conn) error
	Checkpoint          func(string) error
}

func OpenContinuity(ctx context.Context, db *sql.DB, directory, issuer, attachment string) (*Continuity, error) {
	return openContinuity(ctx, db, directory, issuer, attachment, nil)
}
func openContinuity(ctx context.Context, db *sql.DB, directory, issuer, attachment string, enrollment *continuityEnrollment) (*Continuity, error) {
	return openContinuityHeld(ctx, db, directory, issuer, attachment, enrollment)
}

func openContinuityHeld(ctx context.Context, db *sql.DB, directory, issuer, attachment string, enrollment *continuityEnrollment) (*Continuity, error) {
	if !filepath.IsAbs(directory) || !filepath.IsAbs(attachment) || issuer == "" {
		return nil, continuityFailure()
	}
	var exists int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='adhoc_continuity'`).Scan(&exists); err != nil {
		return nil, err
	}
	created := false
	err := sourceFilesystemEffect(ctx, db, func() error {
		if _, err := os.Lstat(directory); os.IsNotExist(err) {
			if exists != 0 {
				return continuityFailure()
			}
			if err = os.Mkdir(directory, 0700); err != nil {
				return err
			}
			created = true
			parent, err := os.Open(filepath.Dir(directory))
			if err != nil {
				return err
			}
			if err = errors.Join(parent.Sync(), parent.Close()); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	info, err := privateDirectory(directory)
	if err != nil {
		return nil, continuityFailure()
	}
	dbInfo, err := os.Stat(attachment)
	if err != nil {
		return nil, continuityFailure()
	}
	issuerDigest, err := boundedContinuityDigest(struct {
		Issuer string `json:"issuer_id"`
	}{issuer})
	if err != nil {
		return nil, err
	}
	attachmentDigest, err := AttachmentDigest(attachment, issuer)
	if err != nil {
		return nil, err
	}
	w := &Continuity{db: db, issuer: issuer, directory: directory, attachment: attachment, issuerDigest: issuerDigest, attachmentDigest: attachmentDigest, directoryIdentity: info, databaseIdentity: dbInfo}
	if enrollment != nil {
		w.checkpoint = enrollment.Checkpoint
	}
	_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityEstablish, witness: w, action: func(ctx context.Context, _ continuityHead) (err error) {
		if err = db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='adhoc_continuity'`).Scan(&exists); err != nil {
			return err
		}
		if exists != 0 {
			return checkedContinuity(ctx, w)
		}
		record, loadErr := checkedContinuityRecord(ctx, w)
		if loadErr != nil {
			if !created && enrollment == nil {
				return loadErr
			}
			// An unpublished DB enrollment capability can recover allocation before
			// witness creation, but may not adopt keys, damaged witnesses or unknown files.
			entries, err := os.ReadDir(directory)
			if err != nil {
				return err
			}
			for _, entry := range entries {
				if entry.Name() != "continuity.lock" && entry.Name() != "continuity.lock.anchor" {
					return continuityFailure()
				}
			}
			anchor, err := randomReference()
			if err != nil {
				return err
			}
			kind, input := "genesis", ""
			if enrollment != nil {
				anchor, kind, input = enrollment.Anchor, enrollment.Kind, enrollment.Input
			}
			h := continuityHead{Version: 1, AnchorID: anchor, IssuerDigest: issuerDigest, AttachmentDigest: attachmentDigest, Summary: continuitySummary{Version: 1, ID: anchor, Kind: kind, Subject: attachmentDigest, Input: input}}
			h.TransitionDigest, err = boundedContinuityDigest(h.Summary)
			if err != nil {
				return err
			}
			h.Digest, err = digestContinuityHead(h)
			if err != nil {
				return err
			}
			record = continuityRecord{Version: 1, State: "enrolling", Head: h}
			if err = persistContinuityRecord(ctx, w, record); err != nil {
				return err
			}
		}
		if record.State != "enrolling" {
			return continuityFailure()
		}
		if enrollment != nil && (record.Head.AnchorID != enrollment.Anchor || record.Head.Summary.Kind != enrollment.Kind || record.Head.Summary.Input != enrollment.Input) {
			return continuityFailure()
		}
		if err = w.boundary("enrolling"); err != nil {
			return err
		}
		conn, err := db.Conn(ctx)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, closeIssuerWriter(conn)) }()
		if _, err = conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
			return err
		}
		committed := false
		defer func() {
			if !committed {
				rollbackIssuerTransaction(ctx, conn, &err)
			}
		}()
		if err = escalation.CheckMaintenanceWriter(ctx, conn); err != nil {
			return err
		}
		if enrollment != nil && enrollment.Commit != nil {
			if err = enrollment.Commit(conn); err != nil {
				return err
			}
		}
		if _, err = conn.ExecContext(ctx, `CREATE TABLE adhoc_continuity (id INTEGER PRIMARY KEY CHECK(id=1),head BLOB NOT NULL)`); err != nil {
			return err
		}
		if err = w.storeDB(ctx, conn, record.Head); err != nil {
			return err
		}
		if err = w.boundary("before_genesis_commit"); err != nil {
			return err
		}
		if _, err = conn.ExecContext(ctx, `COMMIT`); err != nil {
			return err
		}
		committed = true
		if err = w.boundary("database_commit"); err != nil {
			return err
		}
		if err = persistContinuityRecord(context.WithValue(ctx, sourceConnectionKey{}, sourceWriter{db: w.db, conn: conn}), w, continuityRecord{Version: 1, State: "committed", Head: record.Head}); err != nil {
			return err
		}
		return w.boundary("finalized")
	}})
	if err != nil {
		return nil, err
	}
	err = checkedContinuity(ctx, w)
	if err != nil {
		return nil, err
	}
	return w, nil
}

func (w *Continuity) checkIdentity() error {
	i, err := privateDirectory(w.directory)
	if err != nil || !os.SameFile(i, w.directoryIdentity) {
		return continuityFailure()
	}
	i, err = os.Lstat(w.attachment)
	if err != nil || !i.Mode().IsRegular() || !os.SameFile(i, w.databaseIdentity) {
		return continuityFailure()
	}
	return nil
}
func (w *Continuity) load() (r continuityRecord, err error) {
	if err := w.checkIdentity(); err != nil {
		return r, err
	}
	f, err := readContinuityFile(filepath.Join(w.directory, "witness.json"))
	if err != nil {
		return r, continuityFailure()
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	raw, err := io.ReadAll(io.LimitReader(f, continuityRecordLimit+1))
	if err != nil || len(raw) > continuityRecordLimit || daemonproto.DecodeClosed(raw, &r) != nil || r.Version != 1 {
		return r, continuityFailure()
	}
	for _, h := range []*continuityHead{&r.Head, r.Target} {
		if h == nil {
			continue
		}
		digest, e := digestContinuityHead(*h)
		transition, e2 := boundedContinuityDigest(h.Summary)
		if e != nil || e2 != nil || digest != h.Digest || transition != h.TransitionDigest || h.IssuerDigest != w.issuerDigest || h.AttachmentDigest != w.attachmentDigest || h.AnchorID == "" {
			return r, continuityFailure()
		}
	}
	if r.State == "enrolling" && r.Target == nil && r.Head.Sequence == 0 && r.Head.Previous == "" {
		return r, nil
	}
	if r.State == "committed" && r.Target == nil {
		return r, nil
	}
	if r.State != "prepared" || r.Target == nil || r.Head.Sequence == math.MaxUint64 || r.Target.Sequence != r.Head.Sequence+1 || r.Target.Previous != r.Head.Digest || r.Target.AnchorID != r.Head.AnchorID {
		return r, continuityFailure()
	}
	return r, nil
}
func (w *Continuity) save(r continuityRecord) (err error) {
	if err = w.checkIdentity(); err != nil {
		return err
	}
	raw, err := json.Marshal(r)
	if err != nil || len(raw) > continuityRecordLimit {
		return continuityFailure()
	}
	path := filepath.Join(w.directory, "witness.json")
	if _, e := os.Lstat(path); e == nil {
		f, e := openContinuityFile(path, false)
		if e != nil {
			return continuityFailure()
		}
		if e = f.Close(); e != nil {
			return e
		}
	} else if !os.IsNotExist(e) {
		return continuityFailure()
	}
	f, err := os.CreateTemp(w.directory, ".witness-")
	if err != nil {
		return err
	}
	name := f.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = w.boundary("witness_file_sync")
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	if err = w.checkIdentity(); err != nil {
		return err
	}
	if err = os.Rename(name, path); err != nil {
		return err
	}
	dir, err := os.Open(w.directory)
	if err != nil {
		return err
	}
	err = errors.Join(dir.Sync(), dir.Close())
	if err == nil {
		err = w.boundary("witness_directory_sync")
	}
	return err
}
func (w *Continuity) readDB(ctx context.Context) (continuityHead, error) {
	return readContinuityHead(ctx, w.db)
}

func readContinuityHead(ctx context.Context, reader rowReader) (continuityHead, error) {
	var h continuityHead
	var raw []byte
	if err := reader.QueryRowContext(ctx, `SELECT head FROM adhoc_continuity WHERE id=1`).Scan(&raw); err != nil {
		return h, continuityReadFailure(ctx, err)
	}
	if len(raw) > continuityPreimageLimit || daemonproto.DecodeClosed(raw, &h) != nil {
		return h, continuityFailure()
	}
	return h, nil
}

type continuityExec interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (*Continuity) storeDB(ctx context.Context, db continuityExec, h continuityHead) error {
	raw, err := json.Marshal(h)
	if err != nil || len(raw) > continuityPreimageLimit {
		return continuityFailure()
	}
	_, err = db.ExecContext(ctx, `INSERT INTO adhoc_continuity(id,head) VALUES(1,?) ON CONFLICT(id) DO UPDATE SET head=excluded.head`, raw)
	return err
}
func (w *Continuity) recover(ctx context.Context) (continuityHead, error) {
	if w.requireProvenance {
		present, err := verifyAttachmentProvenance(ctx, w.db, w.attachment, w.issuer)
		if err != nil {
			return continuityHead{}, err
		}
		if !present {
			return continuityHead{}, continuityFailure()
		}
	}
	r, err := w.load()
	if err != nil {
		return continuityHead{}, err
	}
	h, err := w.readDB(ctx)
	if err != nil {
		return h, err
	}
	if r.State == "enrolling" {
		if h != r.Head {
			return h, continuityFailure()
		}
		if err = persistRecoveredContinuityRecord(ctx, w, continuityRecord{Version: 1, State: "committed", Head: h}); err != nil {
			return h, err
		}
		return h, w.boundary("finalized")
	}
	if r.State == "committed" {
		if h != r.Head {
			return h, continuityFailure()
		}
		return h, nil
	}
	if h != r.Head && h != *r.Target {
		return h, continuityFailure()
	}
	// Exact PREPARED/previous recovery intentionally performs no DB write.
	if err = persistRecoveredContinuityRecord(ctx, w, continuityRecord{Version: 1, State: "committed", Head: h}); err != nil {
		return h, err
	}
	return h, nil
}
func (w *Continuity) Check(ctx context.Context) error {
	return checkedContinuity(ctx, w)
}
func (w *Continuity) Write(ctx context.Context, kind string, fn func(*sql.Conn) error) error {
	_, err := withContinuityValidation(ctx, continuityRequest{mode: continuityWrite, witness: w, kind: kind, mutate: fn})
	return err
}

func (w *Continuity) writeTransition(ctx context.Context, previous continuityHead, kind string, fn func(*sql.Conn) error) (err error) {
	conn, err := w.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeIssuerWriter(conn)) }()
	if _, err = conn.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			rollbackIssuerTransaction(ctx, conn, &err)
		}
	}()
	if err = escalation.CheckMaintenanceWriter(ctx, conn); err != nil {
		return err
	}
	if err = fn(conn); err != nil {
		return err
	}
	target, err := w.next(previous, kind)
	if err != nil {
		return err
	}
	if err = w.storeDB(ctx, conn, target); err != nil {
		return err
	}
	if err = persistContinuityRecord(context.WithValue(ctx, sourceWriterKey{}, sourceWriter{db: w.db, conn: conn}), w, continuityRecord{Version: 1, State: "prepared", Head: previous, Target: &target}); err != nil {
		return err
	}
	if err = w.boundary("prepared"); err != nil {
		return err
	}
	if _, err = conn.ExecContext(ctx, `COMMIT`); err != nil {
		return err
	}
	committed = true
	if err = w.boundary("database_commit"); err != nil {
		return err
	}
	if err = persistContinuityRecord(context.WithValue(ctx, sourceConnectionKey{}, sourceWriter{db: w.db, conn: conn}), w, continuityRecord{Version: 1, State: "committed", Head: target}); err != nil {
		return err
	}
	return w.boundary("finalized")
}
