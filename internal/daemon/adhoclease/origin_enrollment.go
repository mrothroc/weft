package adhoclease

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/plugin/daemonproto"
)

type originEnrollment struct {
	Version            int       `json:"version"`
	Kind               string    `json:"kind"`
	IssuerID           string    `json:"issuer_id"`
	AttachmentDigest   string    `json:"attachment_digest"`
	Nonce              string    `json:"nonce"`
	FromSchema         string    `json:"from_schema"`
	ToSchema           string    `json:"to_schema"`
	OperatorID         string    `json:"operator_id"`
	EnrolledAt         time.Time `json:"enrolled_at"`
	DrainPolicyVersion int       `json:"drain_policy_version"`
	GrantsRetired      bool      `json:"grants_retired"`
	BindingsClosed     bool      `json:"bindings_closed"`
	OperationsResolved bool      `json:"operations_resolved"`
	ProcessesDrained   bool      `json:"processes_drained"`
}

type originReader interface {
	rowReader
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func legacyDrainRequired() error {
	return daemonproto.ErrorWithKind("CONFLICT", "ad hoc recovery required: drain with the previous host and provider before upgrade", "adhoc_reference_legacy_recovery_required")
}
func requireLegacyDrain(ctx context.Context, q originReader) (err error) {
	var unresolved int
	if err := q.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM adhoc_grants WHERE state NOT IN `+GrantReleasedStatesSQL()+`)+
 (SELECT count(*) FROM adhoc_task_bindings WHERE phase<>'closed')+
 (SELECT count(*) FROM adhoc_operations WHERE state IN ('pending','uncertain'))+
 (SELECT count(*) FROM adhoc_execution_drains d WHERE `+unresolvedDrainWhere(false)+`)`).Scan(&unresolved); err != nil {
		return err
	}
	if unresolved != 0 {
		return legacyDrainRequired()
	}
	rows, err := q.QueryContext(ctx, `SELECT execution_id,drain_receipt FROM adhoc_execution_drains WHERE phase='drained'`)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var id string
		var raw []byte
		if err = rows.Scan(&id, &raw); err != nil {
			return err
		}
		var proof execproc.ProcessEvidence
		if daemonproto.DecodeClosed(raw, &proof) != nil || proof.Nonce != id || !processDrainConfirmed(proof) {
			return legacyDrainRequired()
		}
	}
	return rows.Err()
}
func (s *Store) prepareIssuerEnrollment(ctx context.Context, path string) (record originEnrollment, raw []byte, err error) {
	owner := enrollmentOwner(ctx, Config{Path: path, IssuerDirectory: s.issuerDirectory})
	if owner == nil {
		return record, nil, enrollmentRecovery()
	}

	digest, err := AttachmentDigest(path, s.authorityID)
	if err != nil {
		return record, nil, err
	}
	err = s.write(ctx, func(c *sql.Conn) error {
		if e := owner.lease.CheckOwner(); e != nil {
			return errors.Join(enrollmentRecovery(), e)
		}
		if e := requireLegacyDrain(ctx, c); e != nil {
			return e
		}
		var v2 int
		if e := c.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name IN ('adhoc_continuity','adhoc_issuer_epochs','adhoc_issued_references','adhoc_binding_epochs')`).Scan(&v2); e != nil {
			return e
		}
		if v2 != 0 {
			return continuityFailure()
		}
		e := c.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&raw)
		if e == nil {
			var validation error
			record, validation = validateOriginResume(raw, digest, s.authorityID)
			return validation
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		present, e := checkedContinuityProvenance(ctx, c, path, s.authorityID)
		if e != nil {
			return e
		}
		var version string
		if e = c.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='schema_version'`).Scan(&version); e != nil {
			return e
		}
		if version != "2" {
			return continuityFailure()
		}
		nonce, e := randomReference()
		if e != nil {
			return e
		}
		kind := "issuer_enrollment"
		if !present {
			kind = "legacy_origin_enrollment"
		}
		record = originEnrollment{Version: 1, Kind: kind, IssuerID: s.authorityID, AttachmentDigest: digest, Nonce: nonce, FromSchema: version, ToSchema: "3", OperatorID: strconv.Itoa(os.Geteuid()), EnrolledAt: s.now().UTC(), DrainPolicyVersion: 1, GrantsRetired: true, BindingsClosed: true, OperationsResolved: true, ProcessesDrained: true}
		raw, e = json.Marshal(record)
		if e != nil {
			return e
		}
		if len(raw) > continuityPreimageLimit {
			return continuityFailure()
		}
		_, e = c.ExecContext(ctx, `INSERT INTO _dispatch_admission_meta(key,value) VALUES('adhoc_enrollment',?)`, raw)
		return e
	})
	return record, raw, err
}
func (s *Store) commitIssuerEnrollment(ctx context.Context, c *sql.Conn, path string, record originEnrollment, raw []byte) error {
	if err := requireLegacyDrain(ctx, c); err != nil {
		return err
	}
	var persisted []byte
	if err := c.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&persisted); err != nil || string(persisted) != string(raw) {
		return continuityFailure()
	}
	var keyID string
	keyPath := filepath.Join(s.issuerDirectory, record.Nonce+".key")
	if _, err := os.Lstat(keyPath); os.IsNotExist(err) {
		keyID, err = s.createIssuerKey(record.Nonce)
		if err != nil {
			return err
		}
	} else if err != nil {
		return err
	} else {
		key, err := s.issuerKey(record.Nonce)
		if err != nil {
			return err
		}
		keyID, err = issuerKeyID(record.Nonce, key)
		if err != nil {
			return err
		}
	}
	present, err := checkedContinuityProvenance(ctx, c, path, s.authorityID)
	if err != nil {
		return err
	}
	if !present {
		if record.Kind != "legacy_origin_enrollment" {
			return continuityFailure()
		}
		if err = InitializeAttachmentProvenance(ctx, c, path, s.authorityID); err != nil {
			return err
		}
	}
	if _, err = c.ExecContext(ctx, issuerSchema); err != nil {
		return err
	}
	if _, err = c.ExecContext(ctx, `INSERT INTO adhoc_issuer_epochs VALUES(?,?,1,0,0)`, record.Nonce, keyID); err != nil {
		return err
	}
	if record.Kind == "legacy_origin_enrollment" {
		if _, err = c.ExecContext(ctx, `INSERT INTO _dispatch_admission_meta(key,value) VALUES('legacy_origin_enrollment',?)`, raw); err != nil {
			return err
		}
	}
	_, err = c.ExecContext(ctx, `UPDATE _dispatch_admission_meta SET value=? WHERE key='schema_version'`, record.ToSchema)
	return err
}
func issuerKeyID(epoch string, key ed25519.PrivateKey) (string, error) {
	return boundedContinuityDigest(struct {
		Epoch  string `json:"epoch"`
		Public []byte `json:"public_key"`
	}{epoch, key.Public().(ed25519.PublicKey)})
}

func validEnrollmentOperator(value string) bool {
	id, err := strconv.ParseUint(value, 10, 32)
	return err == nil && strconv.FormatUint(id, 10) == value
}

func validateOriginResume(raw []byte, digest, identity string) (record originEnrollment, err error) {
	if len(raw) > continuityPreimageLimit || daemonproto.DecodeClosed(raw, &record) != nil || record.Version != 1 || record.IssuerID != identity || record.AttachmentDigest != digest || !daemonproto.ValidAdhocNonce(record.Nonce) || record.FromSchema != "2" || record.ToSchema != "3" || !validEnrollmentOperator(record.OperatorID) || record.EnrolledAt.IsZero() || record.EnrolledAt.Location() != time.UTC || !record.GrantsRetired || !record.BindingsClosed || !record.OperationsResolved || !record.ProcessesDrained || record.DrainPolicyVersion != 1 || (record.Kind != "issuer_enrollment" && record.Kind != "legacy_origin_enrollment") {
		return record, continuityFailure()
	}
	return record, nil
}

func (s *Store) validateIssuerResume(ctx context.Context, path string) (*originEnrollment, error) {
	record, _, err := readIssuerResume(ctx, s.db, path, s.authorityID)
	return record, err
}

func readIssuerResume(ctx context.Context, q rowReader, path, identity string) (*originEnrollment, []byte, error) {
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	digest, err := AttachmentDigest(path, identity)
	if err != nil {
		return nil, nil, err
	}
	record, err := validateOriginResume(raw, digest, identity)
	if err != nil {
		return nil, nil, err
	}
	if record.OperatorID != strconv.Itoa(os.Geteuid()) {
		return nil, nil, enrollmentRecovery()
	}
	return &record, raw, nil
}
