package admissionstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/adhoclease/enrollmentlock"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// bootstrapAdhocAuthority selects exclusion using read-only evidence. Ownership
// encloses the complete bootstrap call, including all of its deferred closes.
func (s *Store) bootstrapAdhocAuthority(ctx context.Context, layout runtimepath.Layout, inputs runtimepath.Inputs, administrative, rotate bool) (store *adhoclease.Store, out adhoclease.IssuerEnrollment, err error) {
	defer func() {
		if administrative {
			err = adhocEnrollmentError(err)
		}
	}()
	if err = s.validateAdhocJournal(); err != nil {
		return nil, out, err
	}
	parent, err := inputs.CandidateAuthorityRoot()
	if err != nil {
		return nil, out, err
	}
	cfg := adhoclease.Config{Path: s.path, Layout: layout, IssuerDirectory: parent}
	if err = adhoclease.ValidateIssuerPlacement(cfg); err != nil {
		return nil, out, err
	}
	if rotate {
		return s.bootstrapAdhocAuthorityHeld(ctx, layout, inputs, administrative, rotate)
	}
	identity, statErr := os.Lstat(s.path)
	absent := errors.Is(statErr, os.ErrNotExist)
	if statErr != nil && !absent {
		return nil, out, statErr
	}
	if absent && !administrative {
		return s.bootstrapAdhocAuthorityHeld(ctx, layout, inputs, administrative, rotate)
	}
	provision, qualified := absent, false
	var probeErr, eligibilityBusy error
	var releaseRetained func() error
	if !absent {
		if !administrative {
			ctx, releaseRetained, err = adhoclease.RetainEnrollmentReader(ctx, s.path)
			if err != nil {
				return nil, out, err
			}
			defer func() { err = errors.Join(err, releaseRetained()) }()
		}
		cfg, probeErr = s.adhocConfigMode(ctx, layout, inputs, true, true)
		if probeErr != nil {
			qualified = adhocBootstrapCandidate(probeErr)
			provision = errors.Is(probeErr, errAdhocBootstrapEmpty)
			if !qualified {
				if _, e := adhoclease.EnrollmentEligible(ctx, adhoclease.Config{Path: s.path, Layout: layout}); e != nil {
					return nil, out, e
				}
				return nil, out, probeErr
			}
		} else if administrative {
			// Keep the zero-wait reader attached across the completed-state
			// handoff. Otherwise the creator's last WAL close can take an
			// exclusive lock between classification and the next probe.
			var initialBusy bool
			initialBusy, err = adhoclease.WithEnrollmentReaderStatus(ctx, cfg.ForEnrollment(), func(eligible bool) error {
				provision = eligible
				if eligible {
					return nil
				}
				var e error
				store, out, e = s.bootstrapAdhocAuthorityHeld(ctx, layout, inputs, administrative, rotate)
				return e
			})
			if initialBusy && err != nil && ctx.Err() == nil {
				eligibilityBusy = err
			} else if err != nil || !provision {
				return store, out, err
			}
		} else {
			if !administrative {
				if e := adhoclease.PrepareExistingIssuerProvenance(ctx, cfg); e != nil {
					return nil, out, e
				}
			}
			eligible, e := adhoclease.EnrollmentEligible(ctx, cfg)
			if e != nil {
				var pending interface{ EnrollmentState() string }
				if administrative || !errors.As(e, &pending) || pending.EnrollmentState() != "ENROLLING" {
					return nil, out, e
				}
			} else if !eligible {
				return s.bootstrapAdhocAuthorityHeld(ctx, layout, inputs, administrative, rotate)
			} else {
				provision = true
			}
		}
	}
	// Retain startup activity before creating even inert control infrastructure.
	ctx, finish, err := maintenance.StartHost(ctx, filepath.Dir(filepath.Dir(s.path)), "enrollment", inputs)
	if err != nil {
		return nil, out, err
	}
	defer func() { err = errors.Join(err, finish()) }()
	if provision {
		incomplete, e := s.prepareAdhocOwnerNamespace(ctx, layout, inputs)
		if e != nil {
			return nil, out, e
		}
		if !incomplete {
			return s.bootstrapAdhocAuthorityHeld(ctx, layout, inputs, administrative, rotate)
		}
	} else if err = enrollmentlock.CheckExisting(s.path); err != nil {
		if eligibilityBusy != nil {
			return nil, out, eligibilityBusy
		}
		if probeErr != nil {
			return nil, out, probeErr
		}
		return nil, out, adhocEnrollmentRecovery(err)
	}
	err = adhoclease.WithEnrollmentOwnership(ctx, adhoclease.Config{Path: s.path}, func(scoped context.Context) (callErr error) {
		current, e := os.Lstat(s.path)
		if identity != nil && (e != nil || !os.SameFile(identity, current)) {
			return daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
		}
		freshAbsent := errors.Is(e, os.ErrNotExist)
		if e != nil && !freshAbsent {
			return e
		}
		incomplete := freshAbsent
		if !freshAbsent {
			if eligibilityBusy != nil {
				if e = s.checkAdhocIdentity(identity); e != nil {
					return e
				}
			}
			fresh, classificationErr := s.adhocConfigMode(scoped, layout, inputs, true, true)
			// A successful locator permits only observation after a busy eligibility read.
			// Return before either the qualified initializer or the creating held bootstrap.
			if eligibilityBusy != nil {
				if errors.Is(classificationErr, errAdhocBootstrapEmpty) && adhocBootstrapCandidate(classificationErr) {
					return eligibilityBusy
				}
				if classificationErr != nil {
					return classificationErr
				}
				if fresh.IssuerDirectory != cfg.IssuerDirectory {
					return daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
				}
				if e = adhoclease.ValidateIssuerPlacement(fresh); e != nil {
					return e
				}
				e = adhoclease.WithEnrollmentReader(scoped, fresh, func(eligible bool) error {
					if eligible {
						return eligibilityBusy
					}
					var readErr error
					out, readErr = adhoclease.ReadExistingEnrollment(scoped, fresh)
					return readErr
				})
				if e != nil {
					return e
				}
				return s.checkAdhocIdentity(identity)
			}
			if classificationErr != nil {
				if errors.Is(classificationErr, errAdhocBootstrapEmpty) {
					incomplete = true
				} else if !qualified {
					return classificationErr
				}
			} else {
				if administrative {
					fresh = fresh.ForEnrollment()
				}
				eligible, eligibilityErr := adhoclease.EnrollmentEligible(scoped, fresh)
				if eligibilityErr != nil {
					var pending interface{ EnrollmentState() string }
					if administrative || !errors.As(eligibilityErr, &pending) || pending.EnrollmentState() != "ENROLLING" {
						return eligibilityErr
					}
				} else {
					incomplete = eligible
				}
			}
		}
		if probeErr != nil && !qualified {
			return probeErr
		}
		if incomplete {
			if e = adhoclease.SyncEnrollmentOwnership(scoped, s.path); e != nil {
				return e
			}
		}
		// A qualified probe retains its guarded initializer after native admission,
		// including the original inode, empty/schema and writer-fence rechecks.
		if qualified {
			// Release only immediately before this exclusive initializer starts.
			// Its retained attachment (deferred close below) then holds the WAL
			// index across the held reads; the function defer is the final close.
			// Every other path keeps the retained reader for
			// bootstrapAdhocAuthorityHeld.
			if !administrative && releaseRetained != nil {
				callErr = errors.Join(callErr, releaseRetained())
			}
			if freshAbsent {
				return daemonproto.AdhocReferenceFailure("adhoc_reference_journal_rollback")
			}
			attached, e := s.initializeAdhocAttached(scoped, current)
			if e != nil {
				return e
			}
			defer func() { callErr = errors.Join(callErr, attached.Close()) }()
		}
		store, out, callErr = s.bootstrapAdhocAuthorityHeld(scoped, layout, inputs, administrative, rotate)
		return callErr
	})
	return store, out, err
}

func (s *Store) prepareAdhocOwnerNamespace(ctx context.Context, layout runtimepath.Layout, inputs runtimepath.Inputs) (incomplete bool, err error) {
	// Another admitted creator may already own genesis. Observe its controls
	// before SQLite, then classify the journal only after acquiring that owner.
	pairErr := enrollmentlock.CheckExisting(s.path)
	if pairErr == nil {
		return true, nil
	}
	if !adhocOwnerPairAbsent(pairErr) {
		return false, adhocEnrollmentRecovery(pairErr)
	}
	if _, e := os.Lstat(s.path); e == nil {
		cfg, e := s.adhocConfigMode(ctx, layout, inputs, true, true)
		if e != nil && !errors.Is(e, errAdhocBootstrapEmpty) {
			// Controls can appear after the negative lookup but before this
			// probe. A qualified BUSY may join that owner, never provision or
			// retry SQL on the strength of contention alone.
			if adhocBootstrapCandidate(e) {
				pairErr = enrollmentlock.CheckExisting(s.path)
				if pairErr == nil {
					return true, nil
				}
				if !adhocOwnerPairAbsent(pairErr) {
					return false, adhocEnrollmentRecovery(errors.Join(e, pairErr))
				}
			}
			return false, e
		}
		if e == nil {
			eligible, e := adhoclease.EnrollmentEligible(ctx, cfg)
			if e != nil {
				return false, e
			}
			if !eligible {
				return false, nil
			}
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return false, e
	}
	source := filepath.Dir(filepath.Dir(s.path))
	root, err := os.OpenRoot(source)
	if err != nil {
		return false, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	name := filepath.Base(filepath.Dir(s.path))
	if err = root.Mkdir(name, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return false, err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return false, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false, daemonproto.AdhocReferenceFailure("adhoc_reference_scope_mismatch")
	}
	if err = s.validateAdhocJournal(); err != nil {
		return false, err
	}
	return true, enrollmentlock.Provision(s.path)
}

// adhocOwnerPairAbsent accepts only missing-path leaves in the complete cause
// tree. Hard or unknown siblings and exhausted traversal cannot admit startup.
func adhocOwnerPairAbsent(err error) bool {
	remaining := 256
	var visit func(error) bool
	visit = func(e error) bool {
		if e == nil || remaining == 0 {
			return false
		}
		remaining--
		switch wrapped := e.(type) {
		case interface{ Unwrap() []error }:
			children := wrapped.Unwrap()
			if len(children) == 0 {
				return false
			}
			for _, child := range children {
				if !visit(child) {
					return false
				}
			}
			return true
		case interface{ Unwrap() error }:
			return visit(wrapped.Unwrap())
		default:
			return os.IsNotExist(e)
		}
	}
	return visit(err)
}
