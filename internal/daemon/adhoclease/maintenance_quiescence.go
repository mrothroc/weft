package adhoclease

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

const maintenanceContinuityWait = 250 * time.Millisecond

// MaintenanceQuiescence is observation, not effect authority. It is valid only
// inside the native continuation and does not replace the M0 writer reservation.
type MaintenanceQuiescence struct {
	Clear          bool
	EvidenceDigest string
	export         *maintenanceWitnessExport
}

type maintenanceWitnessExport struct {
	active  atomic.Bool
	context context.Context
	path    string
	payload daemonproto.MaintenancePayload
}

// ExportMaintenanceWitness returns only the fixed projection retained by this native inspection.
// A copied digest, ordinary observation or expired preparation cannot read it.
func (v MaintenanceQuiescence) ExportMaintenanceWitness(ctx context.Context) (daemonproto.MaintenancePayload, error) {
	e := v.export
	if e == nil || !e.active.Load() || e.context.Err() != nil || !sqliteguard.SamePreparedObservation(ctx, e.context, e.path) {
		return daemonproto.MaintenancePayload{}, quiescenceFailure("exclusion_unavailable", ErrConflict)
	}
	out := e.payload
	out.Data = append([]byte{}, out.Data...)
	return out, nil
}

// MaintenanceQuiescenceError distinguishes absent, unresolved and unavailable
// native evidence. No refusal supplies a usable partial observation.
type MaintenanceQuiescenceError struct {
	Reason string
	cause  error
}

func (e *MaintenanceQuiescenceError) Error() string {
	return fmt.Sprintf("maintenance observation refused: %s: %v", e.Reason, e.cause)
}
func (e *MaintenanceQuiescenceError) Unwrap() error { return e.cause }
func quiescenceFailure(reason string, cause error) error {
	return &MaintenanceQuiescenceError{Reason: reason, cause: cause}
}

type maintenanceReadHooks struct {
	open     func(*sql.DB)
	snapshot func(*sql.Tx)
	lockWait func()
}
type continuityWaitObserverKey struct{}

// WithMaintenanceQuiescence is an existing-only, query-only M0 observation. It
// never initializes, repairs, enrolls, rotates, recovers, settles, acknowledges
// or deletes. The native lock remains held through accept, after the read
// transaction closes. Only the native M0 inventory adapter composes this scope
// with a reserved writer and the existing fence; no SQL or scope proof escapes.
func WithMaintenanceQuiescence(ctx context.Context, cfg Config, accept func(MaintenanceQuiescence) error) error {
	return withMaintenanceQuiescence(ctx, cfg, accept, maintenanceReadHooks{})
}

var maintenanceBaseTables = []string{"adhoc_run_epochs", "adhoc_grants", "adhoc_task_bindings", "adhoc_operations", "adhoc_execution_drains"}
var maintenanceIssuerTables = []string{"adhoc_continuity", "adhoc_issuer_epochs", "adhoc_grant_epochs", "adhoc_binding_epochs", "adhoc_issued_references"}

type maintenanceLayout struct {
	version, identity string
	enrolled          bool
	tables            []string
	metadata          [][2][]byte
}

func readMaintenanceLayout(ctx context.Context, tx *sql.Tx) (out maintenanceLayout, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE name GLOB 'adhoc_*' AND type='table' ORDER BY name`)
	if err != nil {
		return out, quiescenceFailure("observation_unavailable", err)
	}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			break
		}
		out.tables = append(out.tables, name)
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return out, quiescenceFailure("observation_unavailable", err)
	}
	var fragments int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name GLOB 'adhoc_*'`).Scan(&fragments); err != nil {
		return out, quiescenceFailure("observation_unavailable", err)
	}
	if fragments != 0 && len(out.tables) == 0 {
		return out, quiescenceFailure("enrollment_unresolved", ErrConflict)
	}
	var present int
	if err = tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE name='_dispatch_admission_meta' AND type='table'`).Scan(&present); err != nil {
		return out, quiescenceFailure("observation_unavailable", err)
	}
	if present == 0 {
		if len(out.tables) == 0 {
			return out, quiescenceFailure("owner_absent", sql.ErrNoRows)
		}
		return out, quiescenceFailure("enrollment_unresolved", sql.ErrNoRows)
	}
	rows, err = tx.QueryContext(ctx, `SELECT key,value FROM _dispatch_admission_meta WHERE key IN ('schema_version','authority_id','adhoc_lock_root','`+AuthorityRootKey+`','attachment_format','attachment_provenance','adhoc_enrollment','legacy_origin_enrollment') ORDER BY key`)
	if err != nil {
		return out, quiescenceFailure("enrollment_unresolved", err)
	}
	values := map[string][]byte{}
	for rows.Next() {
		var key string
		var value []byte
		if err = rows.Scan(&key, &value); err != nil {
			break
		}
		if !utf8.ValidString(key) || !utf8.Valid(value) {
			err = ErrConflict
			break
		}
		values[key] = value
		out.metadata = append(out.metadata, [2][]byte{[]byte(key), value})
	}
	if err = errors.Join(err, rows.Err(), rows.Close()); err != nil {
		return out, quiescenceFailure("enrollment_unresolved", err)
	}
	if len(out.tables) == 0 {
		if len(values["adhoc_enrollment"]) != 0 || len(values["adhoc_lock_root"]) != 0 || len(values[AuthorityRootKey]) != 0 {
			return out, quiescenceFailure("enrollment_unresolved", ErrConflict)
		}
		return out, quiescenceFailure("owner_absent", sql.ErrNoRows)
	}
	out.version, out.identity = string(values["schema_version"]), string(values["authority_id"])
	expected := append([]string{}, maintenanceBaseTables...)
	switch out.version {
	case CurrentSchemaVersion:
		if _, exists := values["adhoc_enrollment"]; exists {
			return out, quiescenceFailure("enrollment_unresolved", enrollmentRecovery())
		}
	case IssuerSchemaVersion:
		out.enrolled = true
		expected = append(expected, maintenanceIssuerTables...)
	default:
		return out, quiescenceFailure("enrollment_unresolved", enrollmentRecovery())
	}
	scripts := []string{schema}
	if out.enrolled {
		scripts = append(scripts, issuerSchema)
	}
	ready, e := schemaObjectsReadyOn(ctx, tx, scripts...)
	if e != nil || !ready {
		return out, quiescenceFailure("enrollment_unresolved", errors.Join(e, ErrConflict))
	}
	slices.Sort(expected)
	if !slices.Equal(out.tables, expected) || !daemonproto.ValidLifecycleID(out.identity) {
		return out, quiescenceFailure("enrollment_unresolved", enrollmentRecovery())
	}
	return out, nil
}

func withMaintenanceQuiescence(ctx context.Context, cfg Config, accept func(MaintenanceQuiescence) error, hooks maintenanceReadHooks) (err error) {
	if ctx.Err() != nil {
		return quiescenceFailure("exclusion_unavailable", ctx.Err())
	}
	if accept == nil || !filepath.IsAbs(cfg.Path) || !filepath.IsAbs(cfg.IssuerDirectory) || filepath.Clean(cfg.Path) != cfg.Path {
		return quiescenceFailure("enrollment_unresolved", ErrConflict)
	}
	if ctx.Value(continuityScopeKey{}) != nil {
		return quiescenceFailure("exclusion_unavailable", ErrConflict)
	}
	info, err := os.Lstat(cfg.Path)
	if errors.Is(err, os.ErrNotExist) {
		return quiescenceFailure("owner_absent", err)
	}
	if err != nil || !info.Mode().IsRegular() {
		return quiescenceFailure("observation_unavailable", errors.Join(err, ErrConflict))
	}
	if err = ValidateIssuerPlacement(cfg); err != nil {
		return quiescenceFailure("enrollment_unresolved", err)
	}
	physical, err := filepath.EvalSymlinks(cfg.Path)
	if err != nil {
		return quiescenceFailure("observation_unavailable", err)
	}
	db, err := sql.Open("sqlite", sqliteuri.File(physical, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(0)"))
	if err != nil {
		return quiescenceFailure("observation_unavailable", err)
	}
	defer func() {
		if closeErr := db.Close(); closeErr != nil {
			err = errors.Join(err, closeErr)
		}
	}()
	db.SetMaxOpenConns(1)
	if hooks.open != nil {
		hooks.open(db)
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return quiescenceFailure("exclusion_unavailable", err)
	}
	layout, e := readMaintenanceLayout(ctx, tx)
	if e = errors.Join(e, tx.Rollback()); e != nil {
		return e
	}
	s := &Store{db: db, layout: cfg.Layout, issuerDirectory: cfg.IssuerDirectory, authorityID: layout.identity}
	var w *Continuity
	absent := false
	if !layout.enrolled {
		_, e = os.Lstat(cfg.IssuerDirectory)
		if !errors.Is(e, os.ErrNotExist) {
			return quiescenceFailure("witness_unresolved", errors.Join(e, ErrConflict))
		}
		absent = true
	} else {
		directoryInfo, e := privateDirectory(cfg.IssuerDirectory)
		if e != nil {
			return quiescenceFailure("witness_unresolved", e)
		}
		directory, e := filepath.EvalSymlinks(cfg.IssuerDirectory)
		if e != nil {
			return quiescenceFailure("witness_unresolved", e)
		}
		issuerDigest, e := boundedContinuityDigest(struct {
			Issuer string `json:"issuer_id"`
		}{layout.identity})
		if e != nil {
			return quiescenceFailure("witness_unresolved", e)
		}
		attachmentDigest, e := AttachmentDigest(physical, layout.identity)
		if e != nil {
			return quiescenceFailure("witness_unresolved", e)
		}
		w = &Continuity{owner: s, db: db, issuer: layout.identity, requireProvenance: true, directory: directory, attachment: physical, issuerDigest: issuerDigest, attachmentDigest: attachmentDigest, directoryIdentity: directoryInfo, databaseIdentity: info}
	}
	request := continuityRequest{mode: continuityInspect, store: s, witness: w, directory: cfg.IssuerDirectory, existing: true, inspectionAbsent: absent, inspectionWait: maintenanceContinuityWait}
	if hooks.lockWait != nil {
		ctx = context.WithValue(ctx, continuityWaitObserverKey{}, hooks.lockWait)
	}
	request.action = func(scoped context.Context, _ continuityHead) error {
		if err := scoped.Err(); err != nil {
			return quiescenceFailure("exclusion_unavailable", err)
		}
		tx, e := db.BeginTx(scoped, &sql.TxOptions{ReadOnly: true})
		if e != nil {
			return quiescenceFailure("exclusion_unavailable", e)
		}
		closed := false
		defer func() {
			if !closed {
				_ = tx.Rollback()
			}
		}()
		current, e := readMaintenanceLayout(scoped, tx)
		if e != nil {
			return e
		}
		if current.identity != layout.identity || current.version != layout.version {
			return quiescenceFailure("source_changed", ErrConflict)
		}
		if hooks.snapshot != nil {
			hooks.snapshot(tx)
		}
		if current.enrolled {
			attachment, e := AttachmentDigest(physical, current.identity)
			if e != nil {
				return quiescenceFailure("witness_unresolved", e)
			}
			var enrollment []byte
			if e = tx.QueryRowContext(scoped, `SELECT value FROM _dispatch_admission_meta WHERE key='adhoc_enrollment'`).Scan(&enrollment); e != nil {
				return quiescenceFailure("enrollment_unresolved", e)
			}
			if _, e = validateOriginResume(enrollment, attachment, current.identity); e != nil {
				return quiescenceFailure("enrollment_unresolved", e)
			}
			if _, e = checkedCommittedIssuer(scoped, tx, w); e != nil {
				return quiescenceFailure("witness_unresolved", e)
			}
		} else {
			if _, e = checkedContinuityProvenance(scoped, tx, physical, current.identity); e != nil {
				return quiescenceFailure("enrollment_unresolved", e)
			}
		}
		if e = maintenanceDrain(scoped, tx); e != nil {
			return e
		}
		if current.enrolled {
			grants, bindings, references, e := issuerDrainCounts(scoped, tx, "", true)
			if e != nil {
				return quiescenceFailure("observation_unavailable", e)
			}
			if grants != 0 {
				return quiescenceFailure("grants_active", referenceRecoveryRequired())
			}
			if bindings != 0 {
				return quiescenceFailure("bindings_active", referenceRecoveryRequired())
			}
			if references != 0 {
				return quiescenceFailure("effects_unresolved", referenceRecoveryRequired())
			}
		}

		if e = validateMaintenanceText(scoped, tx, current.tables); e != nil {
			return e
		}
		scope, e := sqliteguard.FingerprintScope(scoped, tx, current.tables)
		if e != nil {
			return quiescenceFailure("observation_unavailable", e)
		}
		identities := []string{}
		for _, path := range []string{physical} {
			id, e := sqliteguard.FileIdentity(path)
			if e != nil {
				return quiescenceFailure("observation_unavailable", e)
			}
			identities = append(identities, id)
		}
		witnessDigest := "pre-enrollment-absent"
		witnessBytes := []byte(`"pre-enrollment-absent"`)
		if current.enrolled {
			directoryID, e := maintenanceDirectoryIdentity(w.directoryIdentity)
			if e != nil {
				return quiescenceFailure("observation_unavailable", e)
			}
			identities = append(identities, directoryID)
			file, e := readContinuityFile(filepath.Join(w.directory, "witness.json"))
			if e != nil {
				return quiescenceFailure("witness_unresolved", e)
			}
			raw, e := io.ReadAll(io.LimitReader(file, continuityRecordLimit+1))
			e = errors.Join(e, file.Close())
			if e != nil || len(raw) > continuityRecordLimit {
				return quiescenceFailure("witness_unresolved", errors.Join(e, ErrConflict))
			}
			witnessDigest = daemonproto.MaintenanceBytesDigest(raw)
			witnessBytes = append([]byte{}, raw...)
			for _, name := range []string{"continuity.lock", "continuity.lock.anchor", "witness.json"} {
				id, e := sqliteguard.FileIdentity(filepath.Join(w.directory, name))
				if e != nil {
					return quiescenceFailure("witness_unresolved", e)
				}
				identities = append(identities, id)
			}
		} else if _, e = os.Lstat(cfg.IssuerDirectory); !errors.Is(e, os.ErrNotExist) {
			return quiescenceFailure("witness_unresolved", errors.Join(e, ErrConflict))
		}
		after, e := os.Lstat(cfg.Path)
		if e != nil || !os.SameFile(info, after) {
			return quiescenceFailure("source_changed", errors.Join(e, ErrConflict))
		}
		raw, e := json.Marshal(struct {
			Version                                              int
			Attachment, Authority, Layout, Schema, Rows, Witness string
			Metadata                                             [][2][]byte
			Identities                                           []string
		}{1, physical, current.identity, current.version, scope.SchemaDigest, scope.LogicalDigest, witnessDigest, current.metadata, identities})
		if e != nil {
			return quiescenceFailure("observation_unavailable", e)
		}
		var exported *maintenanceWitnessExport
		if sqliteguard.PreparedObservationMatches(ctx, cfg.Path) {
			total := len(witnessBytes)
			for _, member := range current.metadata {
				total += len(member[0]) + len(member[1])
			}
			if total > 1<<18 {
				return quiescenceFailure("observation_unavailable", ErrConflict)
			}
			provenance, e := json.Marshal(current.metadata)
			if e != nil {
				return quiescenceFailure("observation_unavailable", e)
			}
			records := [][]byte{provenance, witnessBytes}
			payload, e := maintenance.EncodeSourceRows(maintenance.SourceRows{Version: 1, SourceID: "adhoc:" + identities[0], SchemaDigest: scope.SchemaDigest, RecordFormats: []string{"adhoc-provenance-v1", "adhoc-witness-v1"}, RecordIDs: []string{"provenance:" + current.identity, "witness:" + current.identity}, Ordinals: []uint64{0, 1}, Records: records})
			if e != nil {
				return quiescenceFailure("observation_unavailable", e)
			}
			exported = &maintenanceWitnessExport{context: ctx, path: cfg.Path, payload: payload}
		}
		if e = tx.Commit(); e != nil {
			return quiescenceFailure("exclusion_unavailable", e)
		}
		closed = true
		// The read transaction ends before the continuation consumes its writer.
		// The enclosing native continuity scope still protects the witness.
		if e = scoped.Err(); e != nil {
			return quiescenceFailure("exclusion_unavailable", e)
		}
		if exported != nil {
			exported.active.Store(true)
			defer exported.active.Store(false)
		}
		return accept(MaintenanceQuiescence{Clear: true, EvidenceDigest: daemonproto.MaintenanceBytesDigest(raw), export: exported})
	}
	_, err = withContinuityValidation(ctx, request)
	var validation *continuityValidationError
	if errors.As(err, &validation) {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrUnavailable) {
			return quiescenceFailure("exclusion_unavailable", err)
		}
		return quiescenceFailure("witness_unresolved", err)
	}
	return err
}

func maintenanceDrain(ctx context.Context, tx *sql.Tx) error {
	// Retain the shared native predicate; these counts only refine its refusal.
	if err := requireLegacyDrain(ctx, tx); err == nil {
		return nil
	} else {
		for _, check := range []struct{ query, reason string }{
			{`SELECT count(*) FROM adhoc_grants WHERE state NOT IN ` + GrantReleasedStatesSQL(), "grants_active"},
			{`SELECT count(*) FROM adhoc_task_bindings WHERE phase<>'closed'`, "bindings_active"},
			{`SELECT count(*) FROM adhoc_operations WHERE state IN ('pending','uncertain')`, "effects_unresolved"},
			{`SELECT count(*) FROM adhoc_execution_drains d WHERE ` + unresolvedDrainWhere(false), "drain_unproven"},
		} {
			var n int
			if e := tx.QueryRowContext(ctx, check.query).Scan(&n); e != nil {
				return quiescenceFailure("observation_unavailable", e)
			}
			if n != 0 {
				return quiescenceFailure(check.reason, err)
			}
		}
		return quiescenceFailure("drain_invalid", err)
	}
}
func validateMaintenanceText(ctx context.Context, tx *sql.Tx, tables []string) error {
	for _, table := range tables {
		rows, e := tx.QueryContext(ctx, "SELECT * FROM "+table)
		if e != nil {
			return quiescenceFailure("observation_unavailable", e)
		}
		columns, e := rows.Columns()
		if e != nil {
			return quiescenceFailure("observation_unavailable", errors.Join(e, rows.Close()))
		}
		for rows.Next() {
			values := make([]any, len(columns))
			dest := make([]any, len(columns))
			for i := range values {
				dest[i] = &values[i]
			}
			if e = rows.Scan(dest...); e != nil {
				break
			}
			for _, v := range values {
				if text, ok := v.(string); ok && !utf8.ValidString(text) {
					e = ErrConflict
					break
				}
			}
			if e != nil {
				break
			}
		}
		if e = errors.Join(e, rows.Err(), rows.Close()); e != nil {
			return quiescenceFailure("observation_unavailable", e)
		}
	}
	return nil
}
