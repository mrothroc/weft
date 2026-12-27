package escalation

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/escalation/inboxschema"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

// openExistingStore uses the normal initializer and migrations, but forbids
// SQLite from creating a replacement if the file disappears after a stat.
// Escape the literal path before adding the SQLite option; immutable mode would
// ignore concurrent WAL writes and is inappropriate for this live store.
func openExistingStore(path string) (*Store, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	return NewStore(sqliteuri.File(absolute, "mode=rw"))
}

// OwnerMigrationHandle is an existing-only metadata handle. It never initializes
// legacy tables or runs data normalization during maintenance.
type OwnerMigrationHandle struct {
	*sqliteguard.Owner
	close func() error
}

func (h *OwnerMigrationHandle) Close() error { return h.close() }
func OpenMigrationOwner(path string) (*OwnerMigrationHandle, error) {
	return openMigrationOwner(context.Background(), path, func(s *Store, path string) sqliteguard.Config { return s.m0Config(path) })
}

func openMigrationOwner(ctx context.Context, path string, configure func(*Store, string) sqliteguard.Config) (*OwnerMigrationHandle, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if err := inboxschema.Probe(ctx, absolute, 5000); err != nil {
		return nil, err
	}
	db, boundary, err := sqliteguard.Open(sqliteuri.File(absolute, "mode=rw"), "escalation_owner_control", []string{"PRAGMA busy_timeout=5000"})
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	fail := func(e error) (*OwnerMigrationHandle, error) { _ = db.Close(); return nil, e }
	version, err := storedSchemaVersion(ctx, db)
	if err != nil {
		return fail(err)
	}
	if version != SchemaVersion {
		return fail(&SchemaVersionMismatchError{Have: version, Want: SchemaVersion})
	}
	if err = verifyInboxTables(ctx, db); err != nil {
		return fail(err)
	}
	if err = sqliteguard.EnsureTables(ctx, db, ownerMigrationDDL, false); err != nil {
		return fail(err)
	}
	store := &Store{db: db}
	owner := sqliteguard.NewOwner(db, configure(store, absolute))
	if _, err = owner.State(ctx); err != nil {
		return fail(err)
	}
	boundary.Enable()
	return &OwnerMigrationHandle{owner, db.Close}, nil
}

// OpenM0Owner is the inactive native composition root. Ordinary opening keeps the
// incomplete profile; native observation and final census ports are mandatory.
func OpenM0Owner(ctx context.Context, path string, prepare public.MaintenanceRequest, ports M0NativePorts) (*M0NativeOwner, error) {
	if err := validateM0NativePorts(ports); err != nil {
		return nil, err
	}
	if err := PreflightM0Profile(prepare.Payload, public.MethodMaintenanceSessionState, prepare); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, sqliteguard.ErrConflict
	}
	before, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	parent, err := os.Stat(filepath.Dir(path))
	if err != nil || !before.Mode().IsRegular() || !parent.IsDir() {
		return nil, sqliteguard.ErrConflict
	}
	plan, err := DecodeM0Plan(prepare.Payload)
	if err != nil {
		return nil, err
	}
	identity, err := sqliteguard.FileIdentity(path)
	if err != nil {
		return nil, err
	}
	if prepare.Session.Target.OwnerID != "native-history" || prepare.Session.Target.StoreID != identity || prepare.Session.Target.Root != plan.RepoRoot {
		return nil, sqliteguard.ErrConflict
	}
	var result *M0NativeOwner
	handle, err := openMigrationOwner(ctx, path, func(s *Store, path string) sqliteguard.Config {
		result = &M0NativeOwner{store: s, path: path, plan: plan, ports: ports}
		return s.completeM0Config(path, prepare.Payload, ports, func() *sqliteguard.Owner {
			if result.OwnerMigrationHandle == nil {
				return nil
			}
			return result.Owner
		})
	})
	if err != nil {
		return nil, err
	}
	after, err := os.Stat(path)
	afterParent, parentErr := os.Stat(filepath.Dir(path))
	if err != nil || parentErr != nil || !os.SameFile(before, after) || !os.SameFile(parent, afterParent) {
		_ = handle.Close()
		return nil, sqliteguard.ErrConflict
	}
	result.OwnerMigrationHandle = handle
	return result, nil
}

// Read-only source/receipt projections share this existing-only owner boundary.
func m0Hash(v any) string { b, _ := json.Marshal(v); return public.MaintenanceBytesDigest(b) }
func m0Empty(p public.MaintenanceRequest, state sqliteguard.State) public.MaintenanceResult {
	var payload public.MaintenancePayload
	if p.Mode == "prepare" {
		// The generic result codec accepts this format and requires a non-nil
		// byte vector plus its digest (maintenance_session_codec.go:171-173).
		payload = public.MaintenancePayload{Format: "maintenance-progress-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)}
	} else {
		payload = p.Payload
	}
	return public.MaintenanceResult{Version: 1, Session: p.Session, Phase: state.Phase, Sources: []public.MaintenanceSource{}, Receipts: []public.MaintenanceReceipt{}, Checkpoints: []public.MaintenanceCheckpoint{}, Commands: []public.MaintenanceCommand{}, RequiredSources: []string{}, Artifacts: []public.MaintenanceArtifact{}, Exports: []public.MaintenanceExport{}, Payload: payload}
}
func m0Records(pages []public.MaintenancePayload) (maintenance.SourceRows, error) {
	all := maintenance.SourceRows{Version: 1, RecordFormats: []string{}, RecordIDs: []string{}, Ordinals: []uint64{}, Records: [][]byte{}}
	for _, page := range pages {
		rows, err := maintenance.DecodeSourceRows(page)
		if err != nil {
			return all, err
		}
		if all.SourceID != "" && (all.SourceID != rows.SourceID || all.SchemaDigest != rows.SchemaDigest) {
			return all, sqliteguard.ErrConflict
		}
		all.SourceID = rows.SourceID
		all.SchemaDigest = rows.SchemaDigest
		for i, id := range rows.RecordIDs {
			if rows.Ordinals[i] != uint64(len(all.Records)) {
				return all, sqliteguard.ErrConflict
			}
			all.RecordFormats = append(all.RecordFormats, rows.RecordFormats[i])
			all.RecordIDs = append(all.RecordIDs, id)
			all.Ordinals = append(all.Ordinals, rows.Ordinals[i])
			all.Records = append(all.Records, rows.Records[i])
		}
	}
	return all, nil
}
func m0Dataset(rows maintenance.SourceRows) string { return m0Hash(rows) }
func historyM0Pages(ctx context.Context, c *sql.Conn, source public.MaintenanceSource) (M0Observation, error) {
	capture, err := sqliteguard.CaptureSourceOn(ctx, c, []string{HistoryTableName, MetadataTableName})
	if err != nil {
		return M0Observation{}, err
	}
	rows := maintenance.SourceRows{Version: 1, SourceID: source.SourceID, SchemaDigest: capture.SchemaDigest, RecordFormats: []string{}, RecordIDs: []string{}, Ordinals: []uint64{}, Records: [][]byte{}}
	for _, table := range capture.Tables {
		for _, values := range table.Rows {
			object := map[string]any{}
			for i, column := range table.Columns {
				object[column] = values[i]
			}
			original, e := json.Marshal(object)
			if e != nil {
				return M0Observation{}, e
			}
			format := "core-history-v0"
			if table.Table == MetadataTableName {
				format = "core-meta-v0"
			}
			rows.RecordFormats = append(rows.RecordFormats, format)
			rows.RecordIDs = append(rows.RecordIDs, format+":"+public.MaintenanceBytesDigest(original))
			rows.Ordinals = append(rows.Ordinals, uint64(len(rows.Records)))
			rows.Records = append(rows.Records, original)
		}
	}
	// Only declared applied evidence contributes to the source head. Transport,
	// artifact, checkpoint and original-operation bookkeeping is excluded.
	evidence, err := c.QueryContext(ctx, "SELECT step_id,original FROM escalation_owner_receipts WHERE substr(step_id,1,24)='maintenance:m0-evidence:' ORDER BY step_id")
	if err != nil {
		return M0Observation{}, err
	}
	for evidence.Next() {
		var id string
		var data []byte
		if err = evidence.Scan(&id, &data); err != nil {
			break
		}
		rows.RecordFormats = append(rows.RecordFormats, "core-m0-evidence-v1")
		rows.RecordIDs = append(rows.RecordIDs, id)
		rows.Ordinals = append(rows.Ordinals, uint64(len(rows.Records)))
		rows.Records = append(rows.Records, data)
	}
	err = errors.Join(err, evidence.Err(), evidence.Close())
	if err != nil {
		return M0Observation{}, err
	}
	source.SchemaDigest = capture.SchemaDigest
	source.LogicalDigest = m0Hash([]string{capture.Fingerprint, m0Dataset(rows)})
	source.ExportDigest = m0Dataset(rows)
	pages := []public.MaintenancePayload{}
	for first := 0; first < len(rows.Records) || first == 0; first += 64 {
		end := min(first+64, len(rows.Records))
		page := rows
		page.RecordFormats = rows.RecordFormats[first:end]
		page.RecordIDs = rows.RecordIDs[first:end]
		page.Ordinals = rows.Ordinals[first:end]
		page.Records = rows.Records[first:end]
		payload, e := maintenance.EncodeSourceRows(page)
		if e != nil {
			return M0Observation{}, e
		}
		pages = append(pages, payload)
		if end == len(rows.Records) {
			break
		}
	}
	return M0Observation{Source: source, Pages: pages, Total: uint64(len(rows.Records))}, nil
}
func m0Image(session public.MaintenanceSession, a public.MaintenanceArtifact) string {
	return m0Hash([]any{1, session.Target, session.Plan.PlanID, session.Plan.ManifestDigest, a.SourceIdentity, a.ArtifactID, a.ContentDigest})
}
func m0View(source, tag, image string) string { return "m0v:" + m0Hash([]any{1, source, tag, image}) }
func m0Source(state sqliteguard.State, id string) (public.MaintenanceSource, error) {
	if state.Plan.Maintenance != nil {
		for _, source := range state.Plan.Maintenance.Sources {
			if source.SourceID == id {
				return source, nil
			}
		}
	}
	return public.MaintenanceSource{}, sqliteguard.ErrConflict
}
func m0Head(heads []public.MaintenanceCheckpoint, id string) (public.MaintenanceCheckpoint, error) {
	for _, h := range heads {
		if h.SourceID == id {
			return h, nil
		}
	}
	return public.MaintenanceCheckpoint{}, sqliteguard.ErrConflict
}
func m0Export(p public.MaintenanceRequest, source public.MaintenanceSource, head public.MaintenanceCheckpoint, view, kind string, payload public.MaintenancePayload) public.MaintenanceExport {
	return public.MaintenanceExport{Issuer: p.Session.Target, PlanID: p.Session.Plan.PlanID, ManifestDigest: p.Session.Plan.ManifestDigest, SourceID: source.SourceID, SourceIdentity: source.Identity, SnapshotID: view, Kind: kind, DatasetDigest: m0Hash([]any{source.SourceID, view, payload.Digest}), Checkpoint: head, Payload: payload, Complete: true}
}
func m0SnapshotOperations(ctx context.Context, c *sql.Conn, state sqliteguard.State) (out []string, err error) {
	rows, err := c.QueryContext(ctx, "SELECT original FROM escalation_owner_receipts WHERE migration_id=? AND substr(step_id,1,22)='maintenance:operation:' ORDER BY step_id", state.Plan.ID)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			return nil, err
		}
		var op m0Operation
		if err = jsonstrict.Decode(raw, &op); err != nil {
			return nil, err
		}
		if op.Method == public.MethodMaintenanceSnapshot {
			p, e := public.DecodeMaintenanceParams(op.Method, op.Request)
			if e != nil {
				return nil, e
			}
			out = append(out, p.OperationID)
		}
	}
	return out, rows.Err()
}
func nativeM0ProofPages(ctx context.Context, c *sql.Conn, state sqliteguard.State, source public.MaintenanceSource) (M0Observation, error) {
	rows, err := c.QueryContext(ctx, "SELECT original FROM escalation_owner_receipts WHERE migration_id=? AND substr(step_id,1,22)='maintenance:operation:' ORDER BY step_id", state.Plan.ID)
	if err != nil {
		return M0Observation{}, err
	}
	originals := []public.MaintenancePayload{}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			break
		}
		var op m0Operation
		if err = jsonstrict.Decode(raw, &op); err != nil {
			break
		}
		if op.Method != public.MethodMaintenanceSessionBegin && op.Method != public.MethodMaintenanceSessionResume {
			continue
		}
		p, e := public.DecodeMaintenanceParams(op.Method, op.Request)
		if e != nil {
			err = e
			break
		}
		r, e := public.DecodeMaintenanceResponse(op.Method, p, op.Result)
		if e != nil {
			err = e
			break
		}
		if op.Method == public.MethodMaintenanceSessionResume && r.Session.Epoch != strconv.FormatInt(state.Epoch, 10) {
			continue
		}
		originals = append(originals, public.MaintenancePayload{Format: op.Method, Digest: public.MaintenanceBytesDigest(op.Result), Data: op.Result})
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return M0Observation{}, err
	}
	data := maintenance.SourceRows{Version: 1, SourceID: source.SourceID, SchemaDigest: source.SchemaDigest, RecordFormats: []string{}, RecordIDs: []string{}, Ordinals: []uint64{}, Records: [][]byte{}}
	for i, original := range originals {
		data.RecordFormats = append(data.RecordFormats, original.Format)
		data.RecordIDs = append(data.RecordIDs, original.Format+":"+original.Digest)
		data.Ordinals = append(data.Ordinals, uint64(i))
		data.Records = append(data.Records, original.Data)
	}
	payload, err := maintenance.EncodeSourceRows(data)
	return M0Observation{Source: source, Pages: []public.MaintenancePayload{payload}, Total: uint64(len(data.Records))}, err
}

func validateM0NativePorts(p M0NativePorts) error {
	if p.Admission == nil || p.Adhoc == nil || p.Quiescence == nil {
		return m0Unsupported(public.MethodMaintenanceSessionState, public.MaintenanceRequest{})
	}
	return nil
}
func PreflightM0Profile(payload public.MaintenancePayload, method string, p public.MaintenanceRequest) error {
	plan, err := DecodeM0Plan(payload)
	if err != nil {
		return m0Unsupported(method, p)
	}
	for _, mapping := range plan.Mappings {
		if mapping.ProviderNamespace != plan.ProviderNamespace || mapping.RepoRoot != plan.RepoRoot {
			return m0Unsupported(method, p)
		}
	}
	switch method {
	case public.MethodMaintenanceSessionState, public.MethodMaintenanceSessionBegin, public.MethodMaintenanceSessionResume:
		if _, err = DecodeM0Plan(p.Payload); err != nil && (method != public.MethodMaintenanceSessionState || p.Prepare) {
			return m0Unsupported(method, p)
		}
	case public.MethodMaintenanceSourceInventory, public.MethodMaintenanceSnapshot:
		if _, err = maintenance.DecodeSourceQuery(p.Payload); err != nil {
			return m0Unsupported(method, p)
		}
	case public.MethodMaintenanceProgress:
		if p.Mode != "prepare" && p.Mode != "apply" {
			return m0Unsupported(method, p)
		}
	default:
		return m0Unsupported(method, p)
	}
	if len(p.Sources) > 0 || len(p.Targets) > 0 {
		if _, e := maintenance.BuildM0OwnerRegistry(p.Sources, p.Targets); e != nil {
			return errors.Join(sqliteguard.ErrConflict, e)
		}
	}
	_, err = public.EncodeMaintenanceParams(method, p)
	return err
}
func m0WitnessReference(source public.MaintenanceSource, observation, content string, size uint64) (public.MaintenancePayload, error) {
	return maintenance.EncodeSourceRows(maintenance.SourceRows{Version: 1, SourceID: source.SourceID, SchemaDigest: source.SchemaDigest, RecordFormats: []string{"sha256", "sha256", "decimal"}, RecordIDs: []string{"inspection", "content", "size"}, Ordinals: []uint64{0, 1, 2}, Records: [][]byte{[]byte(observation), []byte(content), []byte(strconv.FormatUint(size, 10))}})
}

// DecodeM0WitnessReference is consumed by native composition after reopen. It
// contains no witness bytes and grants no export or effect permission.
func DecodeM0WitnessReference(payload public.MaintenancePayload) (inspection, content string, size uint64, err error) {
	rows, err := maintenance.DecodeSourceRows(payload)
	if err != nil {
		return "", "", 0, err
	}
	if !slices.Equal(rows.RecordIDs, []string{"inspection", "content", "size"}) || !slices.Equal(rows.RecordFormats, []string{"sha256", "sha256", "decimal"}) || !slices.Equal(rows.Ordinals, []uint64{0, 1, 2}) {
		return "", "", 0, sqliteguard.ErrConflict
	}
	inspection, content = string(rows.Records[0]), string(rows.Records[1])
	size, err = strconv.ParseUint(string(rows.Records[2]), 10, 64)
	if err != nil || !public.ValidLifecycleDigest(inspection) || !public.ValidLifecycleDigest(content) || size == 0 || size > 1<<20 || strconv.FormatUint(size, 10) != string(rows.Records[2]) {
		return "", "", 0, sqliteguard.ErrConflict
	}
	return inspection, content, size, nil
}
func validateM0WitnessObservation(o M0Observation, frozen public.MaintenanceSource) (public.MaintenancePayload, error) {
	if len(o.Pages) != 1 {
		return public.MaintenancePayload{}, sqliteguard.ErrConflict
	}
	original := o.Pages[0]
	rows, err := maintenance.DecodeSourceRows(original)
	if err != nil {
		return original, err
	}
	inspection, content, size, err := DecodeM0WitnessReference(frozen.Payload)
	if err != nil || inspection != o.EvidenceDigest || content != original.Digest || size != uint64(len(original.Data)) || rows.SourceID != frozen.SourceID || rows.SchemaDigest != frozen.SchemaDigest || !slices.Equal(rows.RecordFormats, []string{"adhoc-provenance-v1", "adhoc-witness-v1"}) || len(rows.Records) != 2 || m0Dataset(rows) != frozen.ExportDigest {
		return original, sqliteguard.ErrConflict
	}
	return original, nil
}
func loadM0Operation(ctx context.Context, c *sql.Conn, state sqliteguard.State, id string) (public.MaintenanceRequest, public.MaintenanceResult, error) {
	var raw []byte
	var digest, kind, target string
	var epoch int64
	err := c.QueryRowContext(ctx, "SELECT original,command_digest,kind,target_id,epoch FROM escalation_owner_receipts WHERE migration_id=? AND step_id=?", state.Plan.ID, "maintenance:operation:"+public.MaintenanceBytesDigest([]byte(id))).Scan(&raw, &digest, &kind, &target, &epoch)
	if err != nil {
		return public.MaintenanceRequest{}, public.MaintenanceResult{}, err
	}
	var stored m0Operation
	if err = jsonstrict.Decode(raw, &stored); err != nil {
		return public.MaintenanceRequest{}, public.MaintenanceResult{}, err
	}
	p, err := public.DecodeMaintenanceParams(stored.Method, stored.Request)
	if err != nil {
		return p, public.MaintenanceResult{}, err
	}
	r, err := public.DecodeMaintenanceResponse(stored.Method, p, stored.Result)
	if err != nil {
		return p, r, err
	}
	actual, err := public.MaintenanceRequestDigest(stored.Method, p)
	if err != nil {
		return p, r, err
	}
	resultDigest, err := public.MaintenanceResultDigest(stored.Method, r)
	if err != nil || stored.Version != 1 || stored.Fingerprint != state.Plan.SourceFingerprint || kind != "inventory" || target != state.Plan.ID || epoch <= 0 || epoch > state.Epoch || p.OperationID != id || actual != digest || len(r.Receipts) != 1 || r.Receipts[0].ResultDigest != resultDigest || p.Session.Plan != state.Plan.Maintenance.Session.Plan || p.Session.SessionID != state.Plan.Maintenance.Session.SessionID {
		return p, r, sqliteguard.ErrConflict
	}
	return p, r, nil
}
func m0DatabasePath(ctx context.Context, c *sql.Conn) (string, error) {
	var seq int
	var name, path string
	err := c.QueryRowContext(ctx, "PRAGMA database_list").Scan(&seq, &name, &path)
	return path, err
}
func prepareM0NativeCommand(state sqliteguard.State, p public.MaintenanceRequest, heads []public.MaintenanceCheckpoint) (public.MaintenanceCommand, error) {
	if err := validateM0NativeInputs(state, p.Inputs); err != nil {
		return public.MaintenanceCommand{}, err
	}
	raw, err := json.Marshal(p.Inputs)
	if err != nil {
		return public.MaintenanceCommand{}, err
	}
	payload, err := maintenance.EncodeSourceRows(maintenance.SourceRows{Version: 1, SourceID: "history:" + p.Session.Target.StoreID, SchemaDigest: heads[0].SchemaDigest, RecordFormats: []string{"maintenance-exports"}, RecordIDs: []string{"handoff"}, Ordinals: []uint64{0}, Records: [][]byte{raw}})
	if err != nil {
		return public.MaintenanceCommand{}, err
	}
	command := public.MaintenanceCommand{Target: p.Session.Target, Plan: p.Session.Plan, SessionID: p.Session.SessionID, PrincipalID: p.Session.PrincipalID, CommandID: "m0c:" + m0Hash([]string{p.OperationID, payload.Digest}), OperationID: "m0a:" + public.MaintenanceBytesDigest([]byte(p.OperationID)), InputExportIDs: []string{}, InputDigest: public.MaintenanceBytesDigest(raw), ExpectedCheckpoints: heads, Payload: payload}
	for _, input := range p.Inputs {
		command.InputExportIDs = append(command.InputExportIDs, input.SourceID+":"+input.SnapshotID)
	}
	command.Digest, err = public.MaintenancePreparedCommandDigest(command)
	return command, err
}

func (h *M0NativeOwner) ReadM0Views(ctx context.Context, p public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	if p.OperationID != "" {
		return h.ReadSession(ctx, p)
	}
	if err = h.PreflightMaintenance(public.MethodMaintenanceSessionState, p); err != nil {
		return out, err
	}
	ctx = sqliteguard.OwnerReadContext(ctx)
	c, err := h.store.db.Conn(sqliteguard.OwnerReadContext(ctx))
	if err != nil {
		return out, err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	state, err := h.StateOn(ctx, c)
	if err != nil {
		return out, err
	}
	operations, err := m0SnapshotOperations(ctx, c, state)
	if err != nil {
		return out, err
	}
	out = m0Empty(p, state)
	index := uint64(0)
	if p.Cursor != "" {
		index, err = strconv.ParseUint(p.Cursor, 10, 64)
		if err != nil {
			return out, sqliteguard.ErrConflict
		}
	}
	type view struct {
		source public.MaintenanceSource
		id     string
	}
	views := []view{}
	for _, operation := range operations {
		_, origin, e := loadM0WitnessArtifact(ctx, c, state, operation)
		if e != nil {
			return out, e
		}
		if origin.Artifacts[0].Format != "sqlite-image-v1" {
			continue
		}
		image := m0Image(origin.Session, origin.Artifacts[0])
		for _, source := range state.Plan.Maintenance.Sources {
			if _, e := m0OwnSource(state, source.SourceID); e != nil {
				continue
			}
			tag := "data"
			if strings.HasPrefix(source.SourceID, "adhoc:") {
				tag = "witness-transport"
			}
			views = append(views, view{source, m0View(source.SourceID, tag, image)})
			if strings.HasPrefix(source.SourceID, "history:") && origin.Session.Epoch == strconv.FormatInt(state.Epoch, 10) {
				proof := source
				proof.InventoryRequest, _ = maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: "session-proof:" + source.SourceID, Representation: "rows"})
				views = append(views, view{proof, m0View(source.SourceID, "session-proof", image)})
			}
		}
	}
	if index > uint64(len(views)) {
		return out, sqliteguard.ErrConflict
	}
	if index == uint64(len(views)) {
		return out, nil
	}
	out.Sources = []public.MaintenanceSource{views[index].source}
	out.SnapshotID = views[index].id
	if index+1 < uint64(len(views)) {
		out.NextCursor = strconv.FormatUint(index+1, 10)
	}
	return out, nil
}

func readRetainedM0Witness(ctx context.Context, c *sql.Conn, plan sqliteguard.Plan, source public.MaintenanceSource) (public.MaintenancePayload, error) {
	var state sqliteguard.State
	state.Plan = plan
	if err := c.QueryRowContext(ctx, "SELECT phase,epoch FROM escalation_owner_control WHERE singleton=1").Scan(&state.Phase, &state.Epoch); err != nil {
		return public.MaintenancePayload{}, err
	}
	_, content, size, err := DecodeM0WitnessReference(source.Payload)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	operations, err := m0SnapshotOperations(ctx, c, state)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	for _, operation := range operations {
		artifact, result, e := loadM0WitnessArtifact(ctx, c, state, operation)
		if e != nil {
			return public.MaintenancePayload{}, e
		}
		if result.Artifacts[0].SourceID != source.SourceID {
			continue
		}
		header := result.Artifacts[0]
		if header.ContentDigest != content || header.SizeBytes != size {
			return public.MaintenancePayload{}, sqliteguard.ErrConflict
		}
		chunk, e := artifact.ReadChunk(ctx, header, 0, size)
		if e != nil {
			return public.MaintenancePayload{}, e
		}
		original := public.MaintenancePayload{Format: maintenance.SourceRowsFormat, Digest: content, Data: chunk.Data}
		rows, e := maintenance.DecodeSourceRows(original)
		if e != nil || rows.SourceID != source.SourceID || rows.SchemaDigest != source.SchemaDigest || m0Dataset(rows) != source.ExportDigest {
			return original, sqliteguard.ErrConflict
		}
		return original, nil
	}
	return public.MaintenancePayload{}, sqliteguard.ErrConflict
}

func verifyM0NativeWitnessImage(ctx context.Context, c *sql.Conn, state sqliteguard.State, path string) (err error) {
	source, err := m0Source(state, "adhoc:"+state.Plan.Maintenance.Session.Target.StoreID)
	if err != nil {
		return err
	}
	if _, err = readRetainedM0Witness(ctx, c, state.Plan, source); err != nil {
		return err
	}
	operations, err := m0SnapshotOperations(ctx, c, state)
	if err != nil {
		return err
	}
	image, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, image.Close()) }()
	for _, operation := range operations {
		_, result, e := loadM0WitnessArtifact(ctx, c, state, operation)
		if e != nil {
			return e
		}
		if result.Artifacts[0].SourceID != source.SourceID {
			continue
		}
		for _, prefix := range []string{"maintenance:artifact:", "maintenance:operation:"} {
			key := prefix + public.MaintenanceBytesDigest([]byte(operation))
			var expected, actual []byte
			query := "SELECT original FROM escalation_owner_receipts WHERE migration_id=? AND step_id=?"
			if e = c.QueryRowContext(ctx, query, state.Plan.ID, key).Scan(&expected); e != nil {
				return e
			}
			if e = image.QueryRowContext(ctx, query, state.Plan.ID, key).Scan(&actual); e != nil {
				return e
			}
			if !bytes.Equal(expected, actual) {
				return sqliteguard.ErrConflict
			}
		}
		return nil
	}
	return sqliteguard.ErrConflict
}

// m0RowsPage slices an already frozen owner capture; the dataset commitment is
// computed over the entire capture, independent of this transport page.
func m0RowsPage(rows maintenance.SourceRows, cursor string, limit uint64) (maintenance.SourceRows, uint64, uint64, error) {
	first := uint64(0)
	if cursor != "" {
		parsed, err := strconv.ParseUint(cursor, 10, 64)
		if err != nil || strconv.FormatUint(parsed, 10) != cursor {
			return rows, 0, 0, sqliteguard.ErrConflict
		}
		first = parsed
	}
	total := uint64(len(rows.Records))
	if first > total || limit == 0 || limit > 64 {
		return rows, 0, 0, sqliteguard.ErrConflict
	}
	end := min(first+limit, total)
	rows.RecordFormats = rows.RecordFormats[first:end]
	rows.RecordIDs = rows.RecordIDs[first:end]
	rows.Ordinals = rows.Ordinals[first:end]
	rows.Records = rows.Records[first:end]
	return rows, first, end, nil
}

// P06 validates transport ordering on the real staging path. Repeat the grouping
// invariants here so owner-specific validation also sees one complete dataset,
// rather than accidentally certifying a final page by itself.
func m0StagedViews(inputs []public.MaintenanceExport) ([]public.MaintenanceExport, map[string]maintenance.SourceRows, error) {
	type group struct {
		last  public.MaintenanceExport
		pages []public.MaintenancePayload
		end   uint64
	}
	groups := map[string]*group{}
	order := []string{}
	for _, input := range inputs {
		key := input.SourceID + ":" + input.SnapshotID
		g := groups[key]
		if g == nil {
			g = &group{}
			groups[key] = g
			order = append(order, key)
		} else {
			prior, next := g.last, input
			prior.Payload = public.MaintenancePayload{}
			next.Payload = public.MaintenancePayload{}
			prior.FirstOrdinal = 0
			next.FirstOrdinal = 0
			prior.RecordCount = 0
			next.RecordCount = 0
			prior.Complete = false
			next.Complete = false
			if g.last.Complete || m0Hash(prior) != m0Hash(next) {
				return nil, nil, sqliteguard.ErrConflict
			}
		}
		if input.Payload.Digest != public.MaintenanceBytesDigest(input.Payload.Data) || input.FirstOrdinal != g.end {
			return nil, nil, sqliteguard.ErrConflict
		}
		if input.Kind == "records" {
			if input.RecordCount > input.TotalRecords-g.end {
				return nil, nil, sqliteguard.ErrConflict
			}
			g.end += input.RecordCount
			if input.Payload.Format == maintenance.SourceRowsFormat {
				g.pages = append(g.pages, input.Payload)
			}
		} else if input.Kind != "snapshot" || !input.Complete {
			return nil, nil, sqliteguard.ErrConflict
		}
		g.last = input
	}
	out := []public.MaintenanceExport{}
	rows := map[string]maintenance.SourceRows{}
	for _, key := range order {
		g := groups[key]
		if !g.last.Complete || g.last.Kind == "records" && g.end != g.last.TotalRecords {
			return nil, nil, sqliteguard.ErrConflict
		}
		if len(g.pages) > 0 {
			all, err := m0Records(g.pages)
			if err != nil || uint64(len(all.Records)) != g.end {
				return nil, nil, sqliteguard.ErrConflict
			}
			rows[key] = all
		}
		g.last.FirstOrdinal = 0
		g.last.RecordCount = g.end
		out = append(out, g.last)
	}
	return out, rows, nil
}

// m0WitnessReadError keeps both the local sentinel and the bridge's existing
// public refusal ahead of an attributable cause. A nested State protocol error
// must not become the Inventory response's public code through errors.As.
type m0WitnessReadError struct{ refusal, cause error }

func (e *m0WitnessReadError) Error() string { return sqliteguard.ErrConflict.Error() }
func (e *m0WitnessReadError) Unwrap() []error {
	return []error{e.refusal, sqliteguard.ErrConflict, e.cause}
}

type m0WitnessReadCause struct{ cause error }

func (e *m0WitnessReadCause) Error() string { return "native witness state observation failed" }
func (e *m0WitnessReadCause) Unwrap() error { return e.cause }
func m0WitnessRefusal(p public.MaintenanceRequest, site string, cause error) error {
	return &m0WitnessReadError{
		refusal: public.MaintenanceError("INTERNAL_ERROR", "maintenance_storage_unavailable", public.MethodMaintenanceSourceInventory, p.OperationID, p.Session.SessionID),
		cause:   &os.PathError{Op: site, Path: "<redacted>", Err: &m0WitnessReadCause{cause: cause}},
	}
}
