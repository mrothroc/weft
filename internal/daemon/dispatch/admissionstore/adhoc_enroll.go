package admissionstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/plugin/transport"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

type authorityRootAdviceError struct {
	error
	root string
}

func (e *authorityRootAdviceError) Unwrap() error                       { return e.error }
func (e *authorityRootAdviceError) RecordedAuthorityRootAdvice() string { return e.root }

// OpenAdhocAuthority is the actual-use bootstrap, including lease renewal and
// the existing owner recovery policy.
func (s *Store) OpenAdhocAuthority(ctx context.Context, layout runtimepath.Layout, inputs runtimepath.Inputs) (*adhoclease.Store, error) {
	store, _, err := s.bootstrapAdhocAuthority(ctx, layout, inputs, false, false)
	return store, err
}

// EnrollAdhocAuthority returns public trust without application construction.
func (s *Store) EnrollAdhocAuthority(ctx context.Context, layout runtimepath.Layout, inputs runtimepath.Inputs, rotate bool) (adhoclease.IssuerEnrollment, error) {
	_, out, err := s.bootstrapAdhocAuthority(ctx, layout, inputs, true, rotate)
	return out, err
}

func (s *Store) bootstrapAdhocAuthorityHeld(ctx context.Context, layout runtimepath.Layout, inputs runtimepath.Inputs, administrative, rotate bool) (_ *adhoclease.Store, out adhoclease.IssuerEnrollment, err error) {
	if !administrative {
		cfg, e := s.adhocConfigMode(ctx, layout, inputs, false, true)
		if e != nil {
			return nil, out, e
		}
		if e = adhoclease.ValidateIssuerPlacement(cfg); e != nil {
			return nil, out, e
		}

		var store *adhoclease.Store
		e = adhoclease.WithEnrollmentPreparation(ctx, cfg, func() error {
			root, e := inputs.AuthorityRoot()
			if e != nil {
				return e
			}
			if root != filepath.Dir(cfg.IssuerDirectory) {
				return daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
			}
			return nil
		}, func(scoped context.Context) error { var e error; store, e = adhoclease.Open(scoped, cfg); return e })
		if e != nil {
			var protocol *transport.ProtocolError
			if errors.As(e, &protocol) && protocol.ErrorKind() == "adhoc_reference_journal_rollback" {
				if root := s.RecordedAuthorityRootAdvice(ctx, filepath.Dir(cfg.IssuerDirectory)); root != "" {
					e = &authorityRootAdviceError{error: e, root: root}
				}
			}
		}
		return store, out, e
	}
	defer func() { err = adhocEnrollmentError(err) }()
	if err = s.validateAdhocJournal(); err != nil {
		return nil, out, err
	}
	parent, err := inputs.CandidateAuthorityRoot()
	if err != nil {
		return nil, out, err
	}
	if err = adhoclease.ValidateIssuerPlacement(adhoclease.Config{Path: s.path, Layout: layout, IssuerDirectory: parent}); err != nil {
		return nil, out, err
	}
	if _, err = os.Lstat(s.path); errors.Is(err, os.ErrNotExist) {
		if rotate {
			return nil, out, daemonproto.ErrorWithKind("NOT_FOUND", "no enrolled ad hoc issuer", "adhoc_enrollment_missing")
		}
		if err = os.MkdirAll(filepath.Dir(s.path), 0700); err != nil {
			return nil, out, err
		}
		file, e := os.OpenFile(s.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e == nil {
			defer func() { err = errors.Join(err, file.Close()) }()
			identity, e := file.Stat()
			if e != nil {
				return nil, out, e
			}
			if err = s.validateAdhocJournal(); err != nil {
				return nil, out, err
			}
			current, e := os.Lstat(s.path)
			if e != nil || !os.SameFile(identity, current) {
				return nil, out, daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
			}
			attached, e := s.initializeAdhocAttached(ctx, identity)
			if e != nil {
				return nil, out, e
			}
			defer func() { err = errors.Join(err, attached.Close()) }()
			if s.beforeEnrollmentClose != nil {
				defer s.beforeEnrollmentClose(attached)
			}
			current, e = os.Lstat(s.path)
			if e != nil || !os.SameFile(identity, current) {
				return nil, out, daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
			}
		} else if !errors.Is(e, os.ErrExist) {
			return nil, out, e
		}
	} else if err != nil {
		return nil, out, err
	}
	if err = s.validateAdhocJournal(); err != nil {
		return nil, out, err
	}
	identity, err := os.Lstat(s.path)
	if err != nil {
		return nil, out, err
	}
	if s.beforeEnrollmentProbe != nil {
		s.beforeEnrollmentProbe()
	}
	cfg, err := s.adhocConfigMode(ctx, layout, inputs, true, true)
	if err != nil && !rotate && ctx.Err() == nil && adhocBootstrapCandidate(err) {
		attached, e := s.initializeAdhocAttached(ctx, identity)
		if e != nil {
			return nil, out, e
		}
		defer func() { err = errors.Join(err, attached.Close()) }()
		// Compose once from the writer-checked committed state. A failure here
		// cannot select initialization again.
		cfg, err = s.adhocConfigMode(ctx, layout, inputs, true, true)
	}
	if err != nil {
		if rotate && errors.Is(err, errAdhocBootstrapEmpty) {
			return nil, out, daemonproto.ErrorWithKind("NOT_FOUND", "no enrolled ad hoc issuer", "adhoc_enrollment_missing")
		}
		// A partial identity must retain the enrollment owner's classification
		// before a locator failure reaches public diagnostics. This read cannot
		// repair metadata, adopt a pending receipt or create continuity material.
		if _, classificationErr := adhoclease.EnrollmentEligible(ctx, adhoclease.Config{Path: s.path, Layout: layout}); classificationErr != nil {
			return nil, out, classificationErr
		}
		return nil, out, err
	}
	if err = adhoclease.ValidateIssuerPlacement(cfg); err != nil {
		return nil, out, err
	}

	if filepath.Dir(cfg.IssuerDirectory) != parent {
		return nil, out, daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
	}
	cfg = cfg.ForEnrollment()
	err = adhoclease.WithEnrollmentReader(ctx, cfg, func(eligible bool) error {
		// The reader has classified again after any pending owner's native lock.
		var err error
		if eligible && rotate {
			out, err = adhoclease.EnrollIssuer(ctx, cfg, true)
			return err
		}
		var createParent func() error
		if eligible && !rotate {
			// An existing parent needs no preparation. Let the issuer owner
			// validate its target before journaling the first creating effect.
			actual, rootErr := inputs.ExistingAuthorityRoot()
			if rootErr == nil {
				if actual != parent {
					return daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
				}
				out, err = adhoclease.EnrollIssuer(ctx, cfg, false)
				return err
			}
			if !errors.Is(rootErr, os.ErrNotExist) {
				return rootErr
			}
			createParent = func() error {
				root, e := inputs.AuthorityRoot()
				if e != nil {
					return e
				}
				if root != parent {
					return daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
				}
				return nil
			}
		}
		err = adhoclease.WithEnrollmentPreparation(ctx, cfg, createParent, func(scoped context.Context) error {
			var e error
			out, e = adhoclease.EnrollIssuer(scoped, cfg, rotate)
			return e
		})
		return err
	})
	return nil, out, err
}

func (s *Store) validateAdhocJournal() error {
	if !filepath.IsAbs(s.path) {
		return daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	for _, path := range []string{filepath.Dir(s.path), s.path} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		physical, err := filepath.EvalSymlinks(path)
		if err != nil || physical != path || info.Mode()&os.ModeSymlink != 0 {
			return daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
		}
		if path != s.path && !info.IsDir() {
			return daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
		}
		if path == s.path && !info.Mode().IsRegular() {
			return daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
		}
	}
	return nil
}
