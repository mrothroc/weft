package adhoclease

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

const issuerSchema = `
ALTER TABLE adhoc_grants ADD COLUMN issuer_epoch TEXT NOT NULL DEFAULT '';
CREATE TABLE adhoc_issuer_epochs (
 epoch TEXT PRIMARY KEY, key_id TEXT NOT NULL UNIQUE,
 current INTEGER NOT NULL CHECK(current IN (0,1)),
 draining INTEGER NOT NULL CHECK(draining IN (0,1)),
 history_only INTEGER NOT NULL CHECK(history_only IN (0,1)));
CREATE UNIQUE INDEX adhoc_one_current_issuer ON adhoc_issuer_epochs(current) WHERE current=1;
CREATE TABLE adhoc_grant_epochs (
 lease_token TEXT PRIMARY KEY REFERENCES adhoc_grants(lease_token),
 epoch TEXT NOT NULL REFERENCES adhoc_issuer_epochs(epoch));
CREATE TABLE adhoc_binding_epochs (
 binding_id TEXT PRIMARY KEY REFERENCES adhoc_task_bindings(binding_id),
 epoch TEXT NOT NULL REFERENCES adhoc_issuer_epochs(epoch),
 revision INTEGER NOT NULL DEFAULT 1 CHECK(revision>0),
 guard_absent INTEGER NOT NULL DEFAULT 0 CHECK(guard_absent IN (0,1)),
 close_intent INTEGER NOT NULL DEFAULT 0,
 hold_intent TEXT);
CREATE TABLE adhoc_issued_references (
 reference_id TEXT PRIMARY KEY, operation_id TEXT NOT NULL UNIQUE,
 lease_token TEXT NOT NULL REFERENCES adhoc_grants(lease_token),
 binding_id TEXT NOT NULL REFERENCES adhoc_task_bindings(binding_id),
 epoch TEXT NOT NULL REFERENCES adhoc_issuer_epochs(epoch),
 request BLOB NOT NULL, outcome BLOB, outcome_kind TEXT,
 CHECK((outcome IS NULL)=(outcome_kind IS NULL)));
CREATE UNIQUE INDEX adhoc_one_unresolved_binding ON adhoc_issued_references(binding_id) WHERE outcome IS NULL;
CREATE TRIGGER adhoc_pin_grant_epoch AFTER INSERT ON adhoc_grants BEGIN
 INSERT INTO adhoc_grant_epochs VALUES(NEW.lease_token,NEW.issuer_epoch);
END;
CREATE TRIGGER adhoc_require_grant_epoch BEFORE INSERT ON adhoc_grants
 WHEN NOT EXISTS(SELECT 1 FROM adhoc_issuer_epochs WHERE epoch=NEW.issuer_epoch AND current=1 AND draining=0)
 BEGIN SELECT RAISE(ABORT,'signed-reference host required'); END;
CREATE TRIGGER adhoc_pin_binding_epoch AFTER INSERT ON adhoc_task_bindings BEGIN
 INSERT INTO adhoc_binding_epochs(binding_id,epoch) SELECT NEW.binding_id,epoch FROM adhoc_grant_epochs WHERE lease_token=NEW.lease_token;
END;
CREATE TRIGGER adhoc_binding_revision AFTER UPDATE OF phase ON adhoc_task_bindings WHEN NEW.phase<>OLD.phase BEGIN
 UPDATE adhoc_binding_epochs SET revision=revision+1 WHERE binding_id=NEW.binding_id;
END;
CREATE TRIGGER adhoc_binding_phase_pin BEFORE UPDATE OF phase ON adhoc_task_bindings
 WHEN NEW.phase<>OLD.phase AND EXISTS(SELECT 1 FROM adhoc_issued_references WHERE binding_id=OLD.binding_id AND outcome IS NULL)
 BEGIN SELECT RAISE(ABORT,'ad hoc reference recovery required'); END;`

func (s *Store) openIssuer(ctx context.Context, attachment, directory string) error {
	var exists int
	if err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='adhoc_issuer_epochs'`).Scan(&exists); err != nil {
		return err
	}
	var resume *originEnrollment
	if exists == 0 {
		var err error
		resume, err = s.validateIssuerResume(ctx, attachment)
		if err != nil {
			return err
		}
		if err := requireLegacyDrain(ctx, s.db); err != nil {
			return err
		}
	}

	if !filepath.IsAbs(directory) {
		return daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
	}
	physicalDirectory, err := executor.CanonicalWorktreePath(directory)
	if err != nil {
		return err
	}
	directory = filepath.FromSlash(physicalDirectory)
	if err = ValidateIssuerPlacement(Config{Path: attachment, Layout: s.layout, IssuerDirectory: directory}); err != nil {
		return err
	}

	s.issuerDirectory = directory
	if s.administrativeScope == nil && exists == 0 {
		var pending []originEnrollment
		if resume != nil {
			pending = append(pending, *resume)
		}
		if e := validateEnrollmentDirectory(directory, pending...); e != nil {
			return e
		}
		if _, _, e := s.prepareIssuerEnrollment(ctx, attachment); e != nil {
			return e
		}
	}
	err = sourceFilesystemEffect(ctx, s.db, func() error {
		if s.administrativeScope == nil {

			if _, e := os.Lstat(directory); os.IsNotExist(e) {
				if exists != 0 {
					return continuityFailure()
				}
				if e = os.Mkdir(directory, 0700); e != nil && !os.IsExist(e) {
					return e
				}
				parent, e := os.Open(filepath.Dir(directory))
				if e != nil {
					return e
				}
				if e = errors.Join(parent.Sync(), parent.Close()); e != nil {
					return e
				}
			} else if e != nil {
				return e
			}
			if _, e := privateDirectory(directory); e != nil {
				return continuityFailure()
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityEstablish, store: s, directory: directory, action: func(ctx context.Context, _ continuityHead) error {
		if err = s.db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='adhoc_issuer_epochs'`).Scan(&exists); err != nil {
			return err
		}
		var enrollment *continuityEnrollment
		if exists == 0 {
			record, raw, err := s.prepareIssuerEnrollment(ctx, attachment)
			if err != nil {
				return err
			}
			input, err := daemonproto.DispatchRequestDigest(raw)
			if err != nil {
				return err
			}
			enrollment = &continuityEnrollment{Anchor: record.Nonce, Kind: record.Kind, Input: input, Commit: func(c *sql.Conn) error { return s.commitIssuerEnrollment(ctx, c, attachment, record, raw) }}
		}
		w, err := openContinuityHeld(ctx, s.db, directory, s.authorityID, attachment, enrollment)
		if err != nil {
			return err
		}
		s.continuity = w
		present, err := checkedContinuityProvenance(ctx, s.db, attachment, s.authorityID)
		if err != nil {
			return err
		}
		if !present {
			// Only a successfully verified existing witness authenticates this
			// pre-provenance v2 metadata migration; legacy adoption used genesis.
			if err = w.Write(ctx, "authority_transition", func(c *sql.Conn) error { return InitializeAttachmentProvenance(ctx, c, attachment, s.authorityID) }); err != nil {
				return err
			}
		}
		w.requireProvenance = true

		_, err = s.referenceKeysWithLock(ctx, "bootstrap", "", true)
		return err
	}})
	return err
}

func outsideDirectory(root, path string) bool {
	if !filepath.IsAbs(root) || !filepath.IsAbs(path) {
		return false
	}
	relative, err := filepath.Rel(root, path)
	return err == nil && (relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)))
}

// canonicalPlacementPath resolves the nearest existing ancestor of path and
// re-appends the not-yet-existing tail unchanged, so placement comparisons see
// the same physical root the issuer resolver produced. It fails closed: only a
// missing tail is tolerated; permission, loop or other resolution errors are
// returned for the caller to refuse rather than allowing.
func canonicalPlacementPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", errors.New("issuer placement path must be absolute")
	}
	physical, err := executor.CanonicalWorktreePath(path)
	if err != nil {
		return "", err
	}
	return filepath.FromSlash(physical), nil
}

func (s *Store) createIssuerKey(epoch string) (string, error) {
	if !daemonproto.ValidAdhocNonce(epoch) {
		return "", continuityFailure()
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return "", err
	}
	path := filepath.Join(s.issuerDirectory, epoch+".key")
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return "", continuityFailure()
	}
	_, err = f.Write(key)
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		return "", err
	}
	dir, err := os.Open(s.issuerDirectory)
	if err != nil {
		return "", err
	}
	if err = errors.Join(dir.Sync(), dir.Close()); err != nil {
		return "", err
	}
	return issuerKeyID(epoch, key)
}

func (s *Store) issuerKey(epoch string) (ed25519.PrivateKey, error) {
	// Epoch is read from the host journal, never from a provider request.
	if !daemonproto.ValidAdhocNonce(epoch) {
		return nil, continuityFailure()
	}
	f, err := readContinuityFile(filepath.Join(s.issuerDirectory, epoch+".key"))
	if err != nil {
		return nil, continuityFailure()
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, ed25519.PrivateKeySize+1))
	if err = errors.Join(readErr, f.Close()); err != nil || len(raw) != ed25519.PrivateKeySize {
		return nil, continuityFailure()
	}
	key := ed25519.NewKeyFromSeed(raw[:ed25519.SeedSize])
	if !key.Equal(ed25519.PrivateKey(raw)) {
		return nil, continuityFailure()
	}
	return key, nil
}

func (s *Store) ReferenceKeys(ctx context.Context, audience string) (map[string]daemonproto.AdhocVerificationKey, error) {
	return s.referenceKeys(ctx, audience, "", true)
}
func (s *Store) referenceKeys(ctx context.Context, audience, keyID string, all bool) (map[string]daemonproto.AdhocVerificationKey, error) {
	return s.referenceKeysWithLock(ctx, audience, keyID, all)
}

func (s *Store) referenceKeysWithLock(ctx context.Context, audience, keyID string, all bool) (keys map[string]daemonproto.AdhocVerificationKey, err error) {
	if s.continuity == nil || !daemonproto.ValidLifecycleID(audience) {
		return nil, continuityFailure()
	}
	ctx = borrowedContinuityContext(ctx, s)
	_, err = withContinuityValidation(ctx, continuityRequest{mode: continuityRecover, store: s, witness: s.continuity, action: func(ctx context.Context, _ continuityHead) error {
		tx, err := s.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }() // Read-only snapshot; release on every error.
		keys, err = s.readReferenceKeys(ctx, tx, audience, keyID, all)
		if err != nil {
			return err
		}
		return tx.Commit()
	}})
	return keys, err
}

type issuerKeyReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func (s *Store) readReferenceKeys(ctx context.Context, reader issuerKeyReader, audience, keyID string, all bool) (keys map[string]daemonproto.AdhocVerificationKey, err error) {
	rows, err := reader.QueryContext(ctx, `SELECT epoch,key_id,history_only FROM adhoc_issuer_epochs WHERE ? OR (?='' AND current=1) OR key_id=?`, all, keyID, keyID)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	keys = make(map[string]daemonproto.AdhocVerificationKey)
	for rows.Next() {
		var epoch, id string
		var historical bool
		if err = rows.Scan(&epoch, &id, &historical); err != nil {
			return nil, err
		}
		key, err := s.issuerKey(epoch)
		if err != nil {
			return nil, err
		}
		derived, err := issuerKeyID(epoch, key)
		if err != nil || derived != id {
			return nil, continuityFailure()
		}
		keys[id] = daemonproto.AdhocVerificationKey{IssuerID: s.authorityID, IssuerEpoch: epoch, Audience: audience, PublicKey: key.Public().(ed25519.PublicKey), HistoryOnly: historical}
	}
	return keys, rows.Err()
}

// TaskEffectRequest is supplied by host orchestration. Scope is the exact
// provider scope snapshot; all acquisition/phase facts are read by this owner.
type TaskEffectRequest struct {
	late              *LateComplete
	Scope             daemonproto.AdhocEffectScope
	OperationID, Kind string
	Command           json.RawMessage
	// Immutable public keys authenticated on the selected provider session,
	// supplied by host composition rather than by a provider RPC.
	VerificationKeys map[string]daemonproto.AdhocVerificationKey
	// This capability belongs to trusted host composition. The issuer calls it
	// under the existing gate and checkpoint transaction, then validates facts.
	ReadStage func(context.Context, *sql.Conn, executor.ArtifactRequest) (executor.RunState, error)
}

func referenceRecoveryRequired() error {
	return &authorityRecoveryError{kind: "adhoc_reference_recovery_required"}
}

func (s *Store) unresolvedReferences(ctx context.Context, q rowReader, lease string) error {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_issued_references WHERE lease_token=? AND outcome IS NULL`, lease).Scan(&count); err != nil {
		return err
	}
	if count != 0 {
		return referenceRecoveryRequired()
	}
	return nil
}

func (s *Store) IssueTaskEffect(ctx context.Context, g Grant, b TaskBinding, req TaskEffectRequest) (p daemonproto.AdhocEffectParams, err error) {
	return s.issueTaskEffect(ctx, g, b, req, nil)
}

func (s *Store) issueTaskEffect(ctx context.Context, g Grant, b TaskBinding, req TaskEffectRequest, recovery *BindingRecovery) (p daemonproto.AdhocEffectParams, err error) {
	audited := recovery != nil && recovery.Audited()
	if audited != (req.Kind == daemonproto.AdhocAuditedRelease) {
		return p, ErrConflict
	}
	var auditID string
	if recovery != nil {
		auditID = recovery.audit.ID
	}
	err = s.withGate(ctx, g.Run.RunID, false, func() error {
		if recovery != nil {
			obs, err := s.proveBindingSettleable(ctx, g, b.ID, recovery.request, recovery.intent.Waived)
			if err != nil {
				return err
			}
			if err := recovery.matchLaunches(obs); err != nil {
				return err
			}
		}
		return s.write(ctx, func(c *sql.Conn) error {
			if req.late != nil {
				if err := req.late.check(ctx, c); err != nil {
					return err
				}
				var issued bool
				if err := c.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM adhoc_operations WHERE lease_token=? AND kind IN ('release','audited_release'))`, g.Run.Lease.Token).Scan(&issued); err != nil {
					return err
				}
				if issued || req.Kind != "release" {
					return ErrConflict
				}
			}
			mode := Mode(daemonproto.AdhocEffectMode(req.Kind))
			checkMode := mode
			if terminal(req.Kind) {
				checkMode = Active
			}
			if e := s.check(ctx, g, checkMode); e != nil {
				return e
			}
			if e := s.requireTaskBinding(ctx, g, b); e != nil {
				return e
			}
			if req.Scope.Audience != b.PluginOwner || req.Scope.StoreID != b.StoreID || req.Scope.TaskRef != g.TaskRef || req.Scope.SourceRoot != g.SourceRoot {
				return ErrConflict
			}
			if e := s.unresolvedReferences(ctx, c, g.Run.Lease.Token); e != nil {
				return e
			}
			if recovery != nil {
				slot, err := recovery.releaseSlot(ctx, c)
				if err != nil {
					return err
				}
				req.OperationID = slot
			}
			var pending int
			if e := c.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_operations WHERE lease_token=? AND state IN ('pending','uncertain') AND (?='' OR operation_id<>?)`, g.Run.Lease.Token, auditID, auditID).Scan(&pending); e != nil {
				return e
			}
			if pending != 0 {
				return referenceRecoveryRequired()
			}
			var phase, epoch, keyID, expires string
			var revision uint64
			var historical, draining bool
			if e := c.QueryRowContext(ctx, `SELECT b.phase,x.revision,x.epoch,e.key_id,e.history_only,e.draining,g.expires_at FROM adhoc_task_bindings b JOIN adhoc_binding_epochs x USING(binding_id) JOIN adhoc_issuer_epochs e ON e.epoch=x.epoch JOIN adhoc_grants g USING(lease_token) WHERE b.binding_id=?`, b.ID).Scan(&phase, &revision, &epoch, &keyID, &historical, &draining, &expires); e != nil {
				return e
			}
			if historical || (draining && req.Kind == "reserve") {
				return daemonproto.AdhocReferenceFailure("adhoc_reference_stale")
			}
			if mode == Acquiring && phase != "requested" || mode == Active && phase != "active" && (req.Kind != "close" || phase != "close_pending") || mode == Settling && phase != "active" && phase != "close_pending" && phase != "held" {
				return ErrConflict
			}
			fingerprint, e := daemonproto.AdhocLeaseFingerprint(s.authorityID, g.Run.Lease.Token, g.Run.Lease.Generation)
			if e != nil {
				return e
			}
			op := daemonproto.AdhocEffectOperation{Version: 2, Scope: req.Scope, AdhocEffectBinding: daemonproto.AdhocEffectBinding{AdhocReceiptBinding: daemonproto.AdhocReceiptBinding{AdhocCorrelation: daemonproto.AdhocCorrelation{Run: daemonproto.AdhocRunBinding{RunID: g.Run.RunID, Attempt: g.Run.Attempt, DispatchedAt: g.Run.DispatchedAt, Placement: g.Run.Placement, PredecessorRunID: g.Run.PredecessorRunID}, ExecutionID: g.OwnerID, LeaseFingerprint: fingerprint, LeaseGeneration: g.Run.Lease.Generation, BindingID: b.ID, ReservationID: b.ReservationID, ActorID: b.ActorID, OperationID: req.OperationID, Kind: req.Kind}, BindingPhase: phase, BindingRevision: revision}, Mode: string(mode)}, Command: req.Command}
			if mode == Recovery {
				// Pending operations were checked above. Only a freshly inspected
				// audited acquisition may settle without establishing general readiness.
				if audited {
					row, e := s.bindingSnapshot(ctx, c, b.ID, g.SourceRoot)
					if e != nil {
						return e
					}
					if row.Newer || row.Token != g.Run.Lease.Token || !GrantReleased(row.GrantState) || revision != recovery.intent.Revision || row.GuardAbsent {
						return ErrBindingRecoveryConflict
					}
				} else if e := recoveryReadyExcept(ctx, c, g, Operation{ID: req.OperationID}, recovery); e != nil {
					return e
				}
				op.DrainID, e = boundedContinuityDigest(struct{ Domain, Binding, Execution, Fingerprint string }{"weft/adhoc-drain/v1", b.ID, g.OwnerID, fingerprint})
				if e != nil {
					return e
				}
			}
			command, e := daemonproto.DecodeAdhocOperationCommand(op)
			if e != nil {
				return daemonproto.AdhocReferenceFailure("adhoc_reference_invalid")
			}
			if crash := command.Crash; crash != nil {
				if req.ReadStage == nil {
					return executor.ErrContinuityBindingMismatch
				}
				state, err := req.ReadStage(ctx, c, executor.ArtifactRequest{Binding: executor.ArtifactBinding{RunID: g.Run.RunID}})
				actual := daemonproto.CrashEvidence(state)
				if err != nil || actual == nil || *actual != *crash || state.Context.AuthorRef != b.ActorID || state.Context.ExecutionID != g.OwnerID || state.Context.Subject.TaskRef != g.TaskRef || state.StageVisits[len(state.StageVisits)-1].GrantFingerprint != fmt.Sprintf("%x", sha256.Sum256([]byte(g.Run.Lease.Token))) {
					return executor.ErrContinuityBindingMismatch
				}
			}
			if command.Artifact != nil && command.Artifact.Binding.Actor != b.ActorID {
				if req.ReadStage == nil {
					return executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil)
				}
				state, e := req.ReadStage(ctx, c, *command.Artifact)
				if e != nil {
					return executor.ArtifactFailure("ARTIFACT_IDENTITY_MISMATCH", nil)
				}
				op.Stage, e = daemonproto.NewAdhocStageWitness(state, *command.Artifact, b.ActorID, g.Run, g.OwnerID, fingerprint)
				if e != nil {
					return e
				}
			}
			digest, e := daemonproto.AdhocOperationDigest(op)
			if e != nil {
				return e
			}
			id, e := randomReference()
			if e != nil {
				return e
			}
			now := s.now().UTC()
			until, e := timefmt.Parse(expires)
			if e != nil {
				return e
			}
			until = minTime(until, now.Add(time.Minute))
			if mode == Recovery {
				until = now.Add(time.Minute)
			}
			key, e := s.issuerKey(epoch)
			if e != nil {
				return e
			}
			attached, ok := req.VerificationKeys[keyID]
			if !ok || attached.IssuerID != s.authorityID || attached.IssuerEpoch != epoch || attached.Audience != req.Scope.Audience || attached.HistoryOnly || !bytes.Equal(attached.PublicKey, key.Public().(ed25519.PublicKey)) {
				return daemonproto.AdhocReferenceFailure("adhoc_reference_bootstrap_required")
			}
			ref, e := daemonproto.SignAdhocEffectReference(daemonproto.AdhocEffectClaims{Version: 1, IssuerID: s.authorityID, IssuerEpoch: epoch, KeyID: keyID, ReferenceID: id, AdhocEffectScope: op.Scope, AdhocEffectBinding: op.AdhocEffectBinding, RequestDigest: digest, IssuedAt: now, NotBefore: now.Add(-2 * referenceClockSkew), AdmitUntil: until}, key)
			if e != nil {
				return e
			}
			p = daemonproto.AdhocEffectParams{Operation: op, Reference: ref}
			raw, e := json.Marshal(p)
			if e != nil {
				return e
			}
			if terminal(req.Kind) {
				r, e := c.ExecContext(ctx, `UPDATE adhoc_grants SET state='settling',terminal_operation_id=? WHERE lease_token=? AND state='active' AND terminal_operation_id IS NULL`, req.OperationID, g.Run.Lease.Token)
				if e != nil {
					return e
				}
				n, e := r.RowsAffected()
				if e != nil {
					return e
				}
				if n != 1 {
					return ErrConflict
				}
			}
			journal, e := NewOperation(req.Kind, op)
			if e != nil {
				return e
			}
			if _, e = c.ExecContext(ctx, `INSERT INTO adhoc_operations(operation_id,lease_token,run_id,attempt,generation,kind,request_digest,payload,state,created_at) VALUES(?,?,?,?,?,?,?,?,'uncertain',?)`, req.OperationID, g.Run.Lease.Token, g.Run.RunID, g.Run.Attempt, g.Run.Lease.Generation, req.Kind, journal.Digest, []byte(journal.Payload), timefmt.Format(now)); e != nil {
				return e
			}
			_, e = c.ExecContext(ctx, `INSERT INTO adhoc_issued_references(reference_id,operation_id,lease_token,binding_id,epoch,request) VALUES(?,?,?,?,?,?)`, id, req.OperationID, g.Run.Lease.Token, b.ID, epoch, raw)
			if e == nil && req.late != nil {
				req.late.row, e = s.bindingSnapshot(ctx, c, b.ID, g.SourceRoot)
			}
			return e
		})
	})
	if err != nil {
		return daemonproto.AdhocEffectParams{}, err
	}
	return p, nil // Publication follows both journal COMMIT and witness fsync.
}

// referenceClockSkew is the trusted clock uncertainty advertised in bootstrap.
// Verifiers tolerate the lower bound (now+skew >= NotBefore) and conservatively
// require now+skew < AdmitUntil. A backdate of twice referenceClockSkew cushions
// a clock sample slightly earlier than the issuer's, including with zero verifier
// skew. It is not needed for lag already covered by the lower-bound tolerance.
// Effect references are published only after journal COMMIT and witness fsync;
// cancellation targets an already durably issued reference. Backdating grants
// no unsigned authority and never extends the upper deadline.
const referenceClockSkew = time.Millisecond

// ReferenceBootstrapForKey verifies continuity and returns just the needed
// durable issuer key. An empty key ID selects the current issuance epoch.
func (s *Store) ReferenceBootstrapForKey(ctx context.Context, audience, keyID string) (daemonproto.AdhocIssuerBootstrap, error) {
	keys, err := s.referenceKeys(ctx, audience, keyID, false)
	if err != nil {
		return daemonproto.AdhocIssuerBootstrap{}, err
	}
	if len(keys) != 1 {
		return daemonproto.AdhocIssuerBootstrap{}, daemonproto.AdhocReferenceFailure("adhoc_reference_issuer_untrusted")
	}
	return issuerBootstrap(audience, keys), nil
}
func issuerBootstrap(audience string, keys map[string]daemonproto.AdhocVerificationKey) daemonproto.AdhocIssuerBootstrap {
	return daemonproto.AdhocIssuerBootstrap{Version: 1, Audience: audience, ClockSkewNS: int64(referenceClockSkew), Keys: keys}
}
func (s *Store) ReferenceBootstrap(ctx context.Context, audience string) (daemonproto.AdhocIssuerBootstrap, error) {
	keys, err := s.ReferenceKeys(ctx, audience)
	if err != nil {
		return daemonproto.AdhocIssuerBootstrap{}, err
	}
	return issuerBootstrap(audience, keys), nil
}

func (s *Store) ReadIssuedTaskEffect(ctx context.Context, g Grant, id string) (p daemonproto.AdhocEffectParams, err error) {
	err = s.withGate(ctx, g.Run.RunID, false, func() error {
		if e := s.CheckReference(ctx, g); e != nil {
			return e
		}
		var raw []byte
		if e := s.db.QueryRowContext(ctx, `SELECT request FROM adhoc_issued_references WHERE operation_id=? AND lease_token=?`, id, g.Run.Lease.Token).Scan(&raw); e != nil {
			return e
		}
		var e error
		p, e = daemonproto.DecodeAdhocEffectParams(raw)
		return e
	})
	return p, err
}

func EffectJournalOperation(p daemonproto.AdhocEffectParams) (Operation, error) {
	op, err := NewOperation(p.Operation.Kind, p.Operation)
	if err != nil {
		return Operation{}, err
	}
	op.ID = p.Operation.OperationID
	return op, nil
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (s *Store) ResolveTaskEffect(ctx context.Context, g Grant, p daemonproto.AdhocEffectParams, raw json.RawMessage) error {
	result, err := daemonproto.DecodeAdhocEffectResult(raw, p)
	if err != nil {
		return err
	}
	return s.withGate(ctx, g.Run.RunID, false, func() error {
		return s.write(ctx, func(c *sql.Conn) error {
			return s.recordTaskReceipt(ctx, c, g, p, result)
		})
	})
}

func (s *Store) recordTaskReceipt(ctx context.Context, c *sql.Conn, g Grant, p daemonproto.AdhocEffectParams, result daemonproto.AdhocEffectResult) error {
	if err := s.CheckReference(ctx, g); err != nil {
		return err
	}
	expected, err := json.Marshal(p)
	if err != nil {
		return err
	}
	receipt, err := json.Marshal(result.Receipt)
	if err != nil {
		return err
	}
	var prior []byte
	if err = c.QueryRowContext(ctx, `SELECT outcome FROM adhoc_issued_references WHERE reference_id=? AND lease_token=? AND request=?`, p.Reference.Claims.ReferenceID, g.Run.Lease.Token, expected).Scan(&prior); err != nil {
		return err
	}
	if prior != nil {
		if string(prior) != string(receipt) {
			return ErrConflict
		}
		return nil
	}
	r, err := c.ExecContext(ctx, `UPDATE adhoc_issued_references SET outcome=?,outcome_kind='receipt' WHERE reference_id=? AND lease_token=? AND request=? AND (outcome IS NULL OR (outcome_kind='receipt' AND outcome=?))`, receipt, p.Reference.Claims.ReferenceID, g.Run.Lease.Token, expected, receipt)
	if err != nil {
		return err
	}
	n, err := r.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrConflict
	}
	// The provider's exact receipt is retained above. The host journal keeps
	// its own established acknowledgement shape for recovery consumers.
	op, err := EffectJournalOperation(p)
	if err != nil {
		return err
	}
	hostReceipt, err := json.Marshal(s.Receipt(g, op))
	if err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, `UPDATE adhoc_operations SET state='confirmed',receipt=?,confirmed_at=COALESCE(confirmed_at,?) WHERE operation_id=? AND lease_token=? AND state IN ('uncertain','confirmed')`, hostReceipt, timefmt.Format(s.now().UTC()), p.Operation.OperationID, g.Run.Lease.Token); err != nil {
		return err
	}
	if result.Receipt.Phase == "closed" || p.Operation.Kind == "reserve" && result.Receipt.Phase == "refused" {
		_, err = c.ExecContext(ctx, `UPDATE adhoc_binding_epochs SET guard_absent=1 WHERE binding_id=?`, p.Operation.BindingID)
	}
	if err != nil {
		return err
	}
	phase := ""
	switch result.Receipt.Phase {
	case "reserved":
		phase = "reserved"
	case "closed":
		phase = "closed"
	case "closing":
		phase = "close_pending"
	case "refused":
		if p.Operation.Kind == "reserve" {
			phase = "closed"
		}
	}
	if phase != "" {
		if _, err = c.ExecContext(ctx, `UPDATE adhoc_task_bindings SET phase=?,plugin_receipt=? WHERE binding_id=?`, phase, receipt, p.Operation.BindingID); err != nil {
			return err
		}
	}
	_, err = c.ExecContext(ctx, `UPDATE adhoc_task_bindings SET phase=CASE
 WHEN (SELECT hold_intent FROM adhoc_binding_epochs WHERE binding_id=?) IS NOT NULL THEN 'held'
 WHEN (SELECT close_intent FROM adhoc_binding_epochs WHERE binding_id=?)=1 THEN 'close_pending'
 ELSE phase END,
 last_error=COALESCE((SELECT hold_intent FROM adhoc_binding_epochs WHERE binding_id=?),last_error)
 WHERE binding_id=? AND phase<>'closed'`, p.Operation.BindingID, p.Operation.BindingID, p.Operation.BindingID, p.Operation.BindingID)
	return err
}

// RotateReferenceIssuer persists drain intent first. A binding retains its
// signing epoch until an exact provider receipt proves its guard is absent.
func (s *Store) RotateReferenceIssuer(ctx context.Context) error {
	ctx = borrowedContinuityContext(ctx, s)
	_, err := withContinuityValidation(ctx, continuityRequest{mode: continuityRecover, store: s, witness: s.continuity, action: func(ctx context.Context, _ continuityHead) error {
		return s.rotateReferenceIssuerHeld(ctx)
	}})
	return err
}

func (s *Store) rotateReferenceIssuerHeld(ctx context.Context) error {
	if err := s.write(ctx, func(c *sql.Conn) error {
		_, err := c.ExecContext(ctx, `UPDATE adhoc_issuer_epochs SET draining=1 WHERE current=1`)
		return err
	}); err != nil {
		return err
	}
	return s.write(ctx, func(c *sql.Conn) error {
		var epoch string
		if err := c.QueryRowContext(ctx, `SELECT epoch FROM adhoc_issuer_epochs WHERE current=1`).Scan(&epoch); err != nil {
			return err
		}
		grants, bindings, references, err := issuerDrainCounts(ctx, c, epoch, false)
		if err != nil {
			return err
		}
		if grants+bindings+references != 0 {
			return referenceRecoveryRequired()
		}
		next, err := randomReference()
		if err != nil {
			return err
		}
		keyID, err := s.createIssuerKey(next)
		if err != nil {
			return err
		}
		if _, err = c.ExecContext(ctx, `UPDATE adhoc_issuer_epochs SET current=0,history_only=1 WHERE epoch=?`, epoch); err != nil {
			return err
		}
		_, err = c.ExecContext(ctx, `INSERT INTO adhoc_issuer_epochs VALUES(?,?,1,0,0)`, next, keyID)
		return err
	})
}

func (s *Store) deferBindingIntent(ctx context.Context, b TaskBinding, hold *string) error {
	return s.write(ctx, func(c *sql.Conn) error {
		var count int
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM adhoc_issued_references WHERE binding_id=? AND outcome IS NULL`, b.ID).Scan(&count); err != nil {
			return err
		}
		if count > 0 {
			if hold != nil {
				_, err := c.ExecContext(ctx, `UPDATE adhoc_binding_epochs SET hold_intent=? WHERE binding_id=?`, *hold, b.ID)
				return err
			}
			_, err := c.ExecContext(ctx, `UPDATE adhoc_binding_epochs SET close_intent=1 WHERE binding_id=?`, b.ID)
			return err
		}
		if hold != nil {
			_, err := c.ExecContext(ctx, `UPDATE adhoc_task_bindings SET phase='held',last_error=? WHERE binding_id=?`, *hold, b.ID)
			return err
		}
		_, err := c.ExecContext(ctx, `UPDATE adhoc_task_bindings SET phase='close_pending' WHERE binding_id=? AND phase<>'closed'`, b.ID)
		return err
	})
}

// Build both forms from the same predicates. Epoch selection is structural so
// an available epoch index can constrain each rotation subquery.
var issuerDrainEpochQuery, issuerDrainAllQuery = func() (string, string) {
	template := `SELECT
 (SELECT count(*) FROM adhoc_grant_epochs x JOIN adhoc_grants g USING(lease_token) WHERE @grant_epoch@g.state NOT IN ` + GrantReleasedStatesSQL() + `),
 (SELECT count(*) FROM adhoc_binding_epochs x JOIN adhoc_task_bindings b USING(binding_id) WHERE @binding_epoch@(b.phase<>'closed' OR x.guard_absent<>1)),
 (SELECT count(*) FROM adhoc_issued_references WHERE @reference_epoch@outcome IS NULL)`
	epoch := strings.NewReplacer("@grant_epoch@", "x.epoch=? AND ", "@binding_epoch@", "x.epoch=? AND ", "@reference_epoch@", "epoch=? AND ").Replace(template)
	all := strings.NewReplacer("@grant_epoch@", "", "@binding_epoch@", "", "@reference_epoch@", "").Replace(template)
	return epoch, all
}()

// issuerDrainCounts is shared by rotation and the query-only maintenance reader.
// Maintenance selects every retained epoch; ordinary rotation selects only
// its original current epoch and retains its existing policy.
func issuerDrainCounts(ctx context.Context, q rowReader, epoch string, all bool) (grants, bindings, references int, err error) {
	query, args := issuerDrainEpochQuery, []any{epoch, epoch, epoch}
	if all {
		query, args = issuerDrainAllQuery, nil
	}
	err = q.QueryRowContext(ctx, query, args...).Scan(&grants, &bindings, &references)
	return
}

// CheckStageRecovery verifies the provider answer against our own settled
// acquisition. Session loss may be tolerated, loss of issuance evidence cannot.
func (s *Store) CheckStageRecovery(ctx context.Context, r daemonproto.StageRecovery) error {
	a := r.Publication
	var fail, publish []byte
	err := s.db.QueryRowContext(ctx, `SELECT x.outcome,y.outcome
 FROM adhoc_operations f
 JOIN adhoc_grants g USING(lease_token)
 JOIN adhoc_task_bindings b USING(lease_token)
 JOIN adhoc_operations l USING(lease_token)
 JOIN adhoc_issued_references x ON x.binding_id=b.binding_id AND x.operation_id=f.operation_id
 JOIN adhoc_issued_references y ON y.binding_id=b.binding_id AND y.operation_id=?
 WHERE f.operation_id=? AND f.kind='fail' AND f.state='confirmed'
 AND l.kind='release' AND l.state='confirmed' AND b.phase='closed'
 AND g.run_id=? AND g.attempt=? AND g.generation=? AND g.state IN ('terminal','revoked')
 AND b.actor_id=? AND b.task_ref=? AND x.outcome_kind='receipt' AND y.outcome_kind='receipt'`,
		a.OperationKey, r.FailureID, a.Binding.RunID, a.Binding.Attempt, a.Binding.Generation, a.Binding.Actor, r.Scope.TaskRef).Scan(&fail, &publish)
	if err != nil {
		return errors.Join(executor.ErrContinuityBindingMismatch, err)
	}
	var f, p daemonproto.AdhocEffectReceipt
	if r.Crash.PublicationKey != a.OperationKey || daemonproto.DecodeClosed(fail, &f) != nil || daemonproto.DecodeClosed(publish, &p) != nil ||
		f.Phase != "closing" || p.Phase != "active" || f.Scope != r.Scope || p.Scope != r.Scope || f.Crash == nil || *f.Crash != r.Crash ||
		p.Artifact == nil || executor.ArtifactDigest(*p.Artifact) != executor.ArtifactDigest(a) {
		return executor.ErrContinuityBindingMismatch
	}
	return nil
}
