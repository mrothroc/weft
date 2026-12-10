package adhoclease

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// EffectAttachment cannot acquire or renew. Its locator comes from host/plugin
// attachment configuration, never from an RPC argument. Opening creates nothing.
type EffectAttachment struct {
	store   *Store
	locator string
}

func OpenEffectAttachment(ctx context.Context, path string, layout runtimepath.Layout, issuerDirectory string) (_ *EffectAttachment, err error) {
	if !filepath.IsAbs(issuerDirectory) {
		return nil, daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
	}
	if !filepath.IsAbs(path) || !filepath.IsAbs(layout.Root) {
		return nil, ErrConflict
	}
	file, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !file.Mode().IsRegular() {
		return nil, ErrConflict
	}
	lockRoot, err := filepath.EvalSymlinks(layout.AdhocEffectLocks())
	if err != nil {
		return nil, err
	}
	info, err := privateDirectory(lockRoot)
	if err != nil {
		return nil, err
	}
	// This entry is outside the bootstrap span, so pin the wait-enabled reader
	// for the provenance pre-step through the eligibility read. The effect
	// attachment opens no exclusive writer; release at return.
	ctx, releaseReader, err := RetainEnrollmentReader(ctx, path)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, releaseReader()) }()
	if err = PrepareExistingIssuerProvenance(ctx, Config{Path: path, Layout: layout, IssuerDirectory: issuerDirectory}); err != nil {
		return nil, err
	}
	var out *EffectAttachment
	err = WithEnrollmentPreparation(ctx, Config{Path: path, Layout: layout, IssuerDirectory: issuerDirectory}, nil, func(scoped context.Context) error {
		var e error
		out, e = openEffectAttachmentPrepared(scoped, path, layout, issuerDirectory, lockRoot, info)
		return e
	})
	return out, err
}

func openEffectAttachmentPrepared(ctx context.Context, path string, layout runtimepath.Layout, issuerDirectory, lockRoot string, info os.FileInfo) (*EffectAttachment, error) {
	db, err := openVerifiedIssuerDB(ctx, connectionURI(path, false))
	if err != nil {
		return nil, err
	}
	s := &Store{db: db, lockRoot: lockRoot, rootIdentity: info, layout: layout, now: time.Now}
	var version, pinned string
	for key, out := range map[string]*string{"schema_version": &version, "authority_id": &s.authorityID, "adhoc_lock_root": &pinned} {
		if err := db.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key=?`, key).Scan(out); err != nil {
			return nil, errors.Join(err, s.Close())
		}
	}
	if (version != "2" && version != "3") || s.authorityID == "" || pinned != lockRoot {
		return nil, errors.Join(ErrConflict, s.Close())
	}
	if err = WithEnrollmentPreparation(ctx, Config{Path: path, Layout: layout, IssuerDirectory: issuerDirectory}, nil, func(scoped context.Context) error {
		return s.openIssuer(scoped, path, issuerDirectory)
	}); err != nil {
		return nil, errors.Join(err, s.Close())
	}

	return &EffectAttachment{s, path}, nil
}
func (a *EffectAttachment) Close() error    { return a.store.Close() }
func (a *EffectAttachment) Locator() string { return a.locator }

// CheckReference authorizes exact historical readback only; no current permission.
func (a *EffectAttachment) CheckReference(ctx context.Context, g Grant) error {
	return a.store.CheckReference(ctx, g)
}
func (s *Store) CheckReference(ctx context.Context, g Grant) error {
	predicate, args, err := s.identity(g)
	if err != nil {
		return err
	}
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT count(*) FROM adhoc_grants WHERE "+predicate, args...).Scan(&count); err != nil {
		return err
	}
	if count != 1 {
		return ErrConflict
	}
	return nil
}
func (a *EffectAttachment) WithTaskEffect(ctx context.Context, g Grant, op Operation, mode Mode, b TaskBinding, fn func() error) error {
	return a.store.WithGrantEffect(ctx, g, op, mode, func() error {
		if err := a.store.requireTaskBinding(ctx, g, b); err != nil {
			return err
		}
		var phase string
		if err := a.store.db.QueryRowContext(ctx, `SELECT phase FROM adhoc_task_bindings WHERE binding_id=?`, b.ID).Scan(&phase); err != nil {
			return err
		}
		switch mode {
		case Acquiring:
			if phase != "requested" {
				return ErrConflict
			}
		case Active:
			if phase != "active" && (op.Kind != "close" || phase != "close_pending") {
				return ErrConflict
			}
		case Settling:
			if phase != "active" && phase != "close_pending" && phase != "held" {
				return ErrConflict
			}
		case Recovery: // Exact retired reference + independent drain was checked above.
		default:
			return ErrConflict
		}
		return fn()
	})
}
