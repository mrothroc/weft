package admissionstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"database/sql"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// AdhocConfig composes explicit authority paths from the existing journal identity
// and the host's persistent-state resolver. It never initializes an absent store.
func (s *Store) AdhocConfig(ctx context.Context, layout runtimepath.Layout, inputs runtimepath.Inputs) (cfg adhoclease.Config, err error) {
	return s.adhocConfig(ctx, layout, inputs, false)
}

// RecordedAuthorityRoot reads, without validating or opening it, the authority
// root an existing store recorded. Absent means the store predates the record.
func (s *Store) RecordedAuthorityRoot(ctx context.Context) (root string, recorded bool, err error) {
	db, err := sql.Open("sqlite", sqliteuri.File(s.path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if err != nil {
		return "", false, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	err = db.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key=?`, adhoclease.AuthorityRootKey).Scan(&root)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return root, err == nil, err
}

// RecordedAuthorityRootAdvice validates a differing locator for display only.
func (s *Store) RecordedAuthorityRootAdvice(ctx context.Context, tried string) string {
	recorded, ok, err := s.RecordedAuthorityRoot(ctx)
	if err != nil || !ok || recorded == tried || adhoclease.CheckRecordedAuthorityRoot(recorded) != nil {
		return ""
	}
	return recorded
}

// ExistingAdhocConfig shares the locator recipe but never initializes state.
func (s *Store) ExistingAdhocConfig(ctx context.Context, layout runtimepath.Layout, inputs runtimepath.Inputs) (adhoclease.Config, error) {
	return s.adhocConfig(ctx, layout, inputs, true)
}

func (s *Store) adhocConfig(ctx context.Context, layout runtimepath.Layout, inputs runtimepath.Inputs, existing bool) (adhoclease.Config, error) {
	return s.adhocConfigMode(ctx, layout, inputs, existing, false)
}

func (s *Store) adhocConfigMode(ctx context.Context, layout runtimepath.Layout, inputs runtimepath.Inputs, existing, candidate bool) (cfg adhoclease.Config, err error) {
	var db *sql.DB
	if existing {
		if _, err := os.Lstat(s.path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return cfg, ErrNotFound
			}
			return cfg, err
		}
		db, err = sql.Open("sqlite", sqliteuri.File(s.path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	} else {
		db, err = s.open(ctx, false)
	}
	if err != nil {
		if existing && candidate {
			return cfg, &adhocBootstrapProbeError{cause: err}
		}
		return cfg, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if existing {
		// Schema presence and emptiness are one SQLite statement/snapshot. A
		// creator commit between separate reads cannot turn an empty first-use
		// observation into an inconsistent-witness refusal.
		var count, objects, pages, free, version, application int
		if err = db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM sqlite_master WHERE type='table' AND name='_dispatch_admission_meta'),
			(SELECT count(*) FROM sqlite_master), page_count, freelist_count, user_version, application_id
			FROM pragma_page_count, pragma_freelist_count, pragma_user_version, pragma_application_id`).Scan(&count, &objects, &pages, &free, &version, &application); err != nil {
			if candidate {
				return cfg, &adhocBootstrapProbeError{cause: err}
			}
			return cfg, err
		}
		if count == 0 {
			if candidate {
				empty := pages <= 1 && free == 0 && version == 0 && application == 0
				if objects == 0 && empty {
					return cfg, errAdhocBootstrapEmpty
				}
				return cfg, adhocEnrollmentRecovery(ErrNotFound)
			}
			return cfg, ErrNotFound
		}
	}
	authority, err := readAuthority(ctx, db)
	if err != nil {
		return cfg, err
	}
	raw, err := json.Marshal(struct {
		Issuer string `json:"issuer"`
	}{authority})
	if err != nil {
		return cfg, err
	}
	digest, err := daemonproto.DispatchRequestDigest(raw)
	if err != nil {
		return cfg, err
	}
	resolver := inputs.CandidateAuthorityRoot
	if existing {
		resolver = inputs.ExistingAuthorityRoot
	}
	if candidate {
		resolver = inputs.CandidateAuthorityRoot
	}
	root, err := resolver()
	if err != nil {
		return cfg, err
	}
	cfg = adhoclease.Config{Path: s.path, Layout: layout, IssuerDirectory: filepath.Join(root, digest)}
	if !existing && !candidate {
		if err = adhoclease.ValidateIssuerPlacement(cfg); err != nil {
			return adhoclease.Config{}, err
		}
		// Locating an existing parent has no creating effect to journal. Retain
		// preparation immediately before the owner creates an absent parent.
		actual, rootErr := inputs.ExistingAuthorityRoot()
		if rootErr != nil && !errors.Is(rootErr, os.ErrNotExist) {
			return adhoclease.Config{}, rootErr
		}
		if rootErr == nil {
			if actual != root {
				return adhoclease.Config{}, daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
			}
			return cfg, nil
		}
		err = adhoclease.WithEnrollmentPreparation(ctx, cfg, func() error {
			actual, e := inputs.AuthorityRoot()
			if e != nil {
				return e
			}
			if actual != root {
				return daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
			}
			return nil
		}, func(context.Context) error { return nil })
		if err != nil {
			return adhoclease.Config{}, err
		}
	}
	return cfg, nil
}
