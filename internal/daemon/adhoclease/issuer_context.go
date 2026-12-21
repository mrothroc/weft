package adhoclease

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
)

// ExistingIssuer verifies public issuer snapshots without enrollment or witness
// recovery. SQLite may manage its native WAL/SHM companions, never logical data.
type ExistingIssuer struct{ store *Store }

func issuerContextMissing() error {
	return daemonproto.ErrorWithKind("NOT_FOUND", "no enrolled ad hoc issuer context", "adhoc_issuer_context_missing")
}

func issuerContextRecovery() error {
	return daemonproto.ErrorWithKind("CONFLICT", "ad hoc issuer requires separate recovery", "adhoc_issuer_context_recovery_required")
}

// OpenExistingIssuer opens only an existing, physically bound enrollment. It
// never invokes the enrollment-capable Store/OpenContinuity paths.
func OpenExistingIssuer(ctx context.Context, cfg Config) (_ *ExistingIssuer, err error) {
	if !filepath.IsAbs(cfg.Path) || !filepath.IsAbs(cfg.IssuerDirectory) {
		return nil, issuerContextMissing()
	}
	info, err := os.Lstat(cfg.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, issuerContextMissing()
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, authorityUnsafeFailure()
	}
	physical, err := filepath.EvalSymlinks(cfg.Path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, issuerContextMissing()
	}
	if err != nil {
		return nil, err
	}
	source, relative := filepath.Dir(cfg.Path), filepath.Base(cfg.Path)
	if filepath.Base(source) == ".weft" {
		source = filepath.Dir(source)
		relative = filepath.Join(".weft", relative)
	}
	physicalSource, err := executor.CanonicalWorktreePath(source)
	if err != nil {
		return nil, err
	}
	if physical != filepath.Join(filepath.FromSlash(physicalSource), relative) {
		return nil, continuityFailure()
	}
	db, err := sql.Open("sqlite", sqliteuri.File(physical, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, layout: cfg.Layout, issuerDirectory: cfg.IssuerDirectory}
	defer func() {
		if err != nil {
			err = errors.Join(err, db.Close())
		}
	}()
	var count int
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('_dispatch_admission_meta','adhoc_issuer_epochs','adhoc_continuity')`).Scan(&count); err != nil {
		return nil, err
	}
	if count != 3 {
		return nil, issuerContextMissing()
	}
	identity, readErr := withContinuityValidation(ctx, continuityRequest{mode: continuityIssuerRead, store: s, reader: db})
	if readErr != nil {
		return nil, readErr
	}
	s.authorityID = identity.identity
	directory, err := executor.CanonicalWorktreePath(cfg.IssuerDirectory)
	if err != nil {
		return nil, err
	}
	s.issuerDirectory = filepath.FromSlash(directory)
	if err = ValidateIssuerPlacement(Config{Path: physical, Layout: cfg.Layout, IssuerDirectory: s.issuerDirectory}); err != nil {
		return nil, err
	}

	directoryInfo, err := privateDirectory(s.issuerDirectory)
	if err != nil {
		return nil, authorityPathFailure(err)
	}
	fileInfo, err := os.Lstat(physical)
	if err != nil {
		return nil, authorityPathFailure(err)
	}
	if !fileInfo.Mode().IsRegular() {
		return nil, authorityUnsafeFailure()
	}
	issuerDigest, err := boundedContinuityDigest(struct {
		Issuer string `json:"issuer_id"`
	}{s.authorityID})
	if err != nil {
		return nil, err
	}
	attachmentDigest, err := AttachmentDigest(physical, s.authorityID)
	if err != nil {
		return nil, err
	}
	s.continuity = &Continuity{db: db, issuer: s.authorityID, requireProvenance: true, directory: s.issuerDirectory, attachment: physical, issuerDigest: issuerDigest, attachmentDigest: attachmentDigest, directoryIdentity: directoryInfo, databaseIdentity: fileInfo}
	if _, err = withContinuityValidation(ctx, continuityRequest{mode: continuityBinding, store: s, witness: s.continuity}); err != nil {
		return nil, err
	}
	return &ExistingIssuer{store: s}, nil
}

func (r *ExistingIssuer) Close() error { return r.store.db.Close() }

// ReferenceBootstrapForKey uses one SQLite snapshot under the native authority
// lock. No network, formatting or provider callback executes in this section.
func (r *ExistingIssuer) ReferenceBootstrapForKey(ctx context.Context, audience, keyID string) (out daemonproto.AdhocIssuerBootstrap, err error) {
	w := r.store.continuity
	if !daemonproto.ValidLifecycleID(audience) {
		return out, continuityFailure()
	}
	_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityInspect, store: r.store, witness: w, existing: true, action: func(ctx context.Context, _ continuityHead) error {
		var e error
		out, e = r.referenceBootstrapHeld(ctx, audience, keyID)
		return e
	}})
	return out, err
}

func (r *ExistingIssuer) referenceBootstrapHeld(ctx context.Context, audience, keyID string) (daemonproto.AdhocIssuerBootstrap, error) {
	value, _, err := r.issuerSnapshotHeld(ctx, audience, keyID, false)
	return value, err
}

func (r *ExistingIssuer) issuerSnapshotHeld(ctx context.Context, audience, keyID string, administrative bool) (out daemonproto.AdhocIssuerBootstrap, head continuityHead, err error) {
	s, w := r.store, r.store.continuity
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return out, head, err
	}
	defer func() { _ = tx.Rollback() }() // Also releases the read snapshot on refusals.
	head, err = checkedCommittedIssuer(ctx, tx, w)
	if err != nil {
		return out, head, err
	}
	var currentID string
	if administrative {
		var version, locator string
		if err = tx.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'`).Scan(&version); err != nil || (version != "2" && version != "3") {
			return out, head, issuerContextRecovery()
		}
		if err = tx.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_lock_root'`).Scan(&locator); err != nil {
			return out, head, issuerContextRecovery()
		}
		expected, err := executor.CanonicalWorktreePath(s.layout.AdhocEffectLocks())
		if err != nil || locator != filepath.FromSlash(expected) {
			return out, head, continuityFailure()
		}
		var current int
		if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_issuer_epochs WHERE current=1 AND history_only=0`).Scan(&current); err != nil || current != 1 {
			return out, head, issuerContextRecovery()
		}
		if err = tx.QueryRowContext(ctx, `SELECT key_id FROM adhoc_issuer_epochs WHERE current=1`).Scan(&currentID); err != nil {
			return out, head, issuerContextRecovery()
		}
	}

	keys, err := s.readReferenceKeys(ctx, tx, audience, keyID, administrative)
	if err != nil {
		return out, head, err
	}
	if administrative {
		key, ok := keys[currentID]
		if !ok || key.HistoryOnly {
			return out, head, issuerContextRecovery()
		}
		keys = map[string]daemonproto.AdhocVerificationKey{currentID: key}
	}
	if len(keys) != 1 {
		return out, head, issuerContextMissing()
	}
	if err = checkedContinuityIdentity(ctx, w); err != nil {
		return out, head, err
	}
	if err = commitReadTx(ctx, tx); err != nil {
		return out, head, err
	}
	return issuerBootstrap(audience, keys), head, nil
}

func verifyCommittedIssuer(ctx context.Context, q rowReader, w *Continuity) (continuityHead, error) {
	var identity string
	if err := q.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='authority_id'`).Scan(&identity); err != nil {
		return continuityHead{}, continuityReadFailure(ctx, err)
	}
	if identity != w.issuer {
		return continuityHead{}, continuityFailure()
	}
	present, err := verifyAttachmentProvenance(ctx, q, w.attachment, identity)
	if err != nil {
		return continuityHead{}, err
	}
	if !present {
		return continuityHead{}, continuityFailure()
	}
	record, err := w.load()
	if err != nil {
		return continuityHead{}, err
	}
	if record.State != "committed" {
		return continuityHead{}, &issuerRecoveryStateError{state: strings.ToUpper(record.State), cause: issuerContextRecovery()}
	}
	head, err := readContinuityHead(ctx, q)
	if err != nil {
		return continuityHead{}, err
	}
	if head != record.Head {
		return continuityHead{}, continuityFailure()
	}
	return head, nil
}
