package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/sqliteuri"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/sqliteguard"
)

func (s *SQLiteStore) m0Config() sqliteguard.Config {
	config := s.migrationConfig()
	config.SourcePath = s.dbPath
	config.Coverage = &sqliteguard.CoverageDeclaration{OwnerID: "provider", Revision: "source-effects-v1", Required: []string{"E14", "E15", "E16", "E29"}, Guarded: []string{"E15"}}
	config.CurrentSources = func(ctx context.Context, c *sql.Conn, p sqliteguard.Plan) ([]public.MaintenanceSource, error) {
		source, err := s.providerSource(ctx, c, p)
		if err != nil {
			return nil, err
		}
		return []public.MaintenanceSource{source}, nil
	}
	config.Operate = func(ctx context.Context, c *sql.Conn, state sqliteguard.State, method string, p public.MaintenanceRequest, _ []public.MaintenanceCheckpoint) (public.MaintenanceResult, error) {
		if method != public.MethodMaintenanceSourceInventory {
			return public.MaintenanceResult{}, public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", method, p.OperationID, p.Session.SessionID)
		}
		query, err := decodeLocalMaintenanceQuery(p.Payload, method)
		if err != nil {
			return public.MaintenanceResult{}, err
		}
		source, err := s.providerSource(ctx, c, state.Plan)
		if err != nil {
			return public.MaintenanceResult{}, err
		}
		if query.SourceIdentity != source.Identity {
			return public.MaintenanceResult{}, sqliteguard.ErrConflict
		}
		// The incomplete profile exposes only source facts internally. Export capsules,
		// proof and artifact preparation must be present before public preflight passes.
		return public.MaintenanceResult{Version: 1, Session: p.Session, Phase: state.Phase, Sources: []public.MaintenanceSource{source}, Receipts: []public.MaintenanceReceipt{}, Checkpoints: []public.MaintenanceCheckpoint{}, Commands: []public.MaintenanceCommand{}, RequiredSources: []string{}, Artifacts: []public.MaintenanceArtifact{}, Exports: []public.MaintenanceExport{}, Payload: p.Payload}, nil
	}
	return config
}

func (s *SQLiteStore) providerSource(ctx context.Context, c *sql.Conn, p sqliteguard.Plan) (public.MaintenanceSource, error) {
	var out public.MaintenanceSource
	// Verify namespace/root on this caller's transaction, never through a service
	// that borrows the store's only connection again.
	if err := s.migrationConfig().Verify(ctx, c, p); err != nil {
		return out, err
	}
	identity, err := sqliteguard.FileIdentity(s.dbPath)
	if err != nil {
		return out, err
	}
	tables, err := providerM0Tables(ctx, c)
	if err != nil {
		return out, err
	}
	capture, err := sqliteguard.CaptureSourceOn(ctx, c, tables)
	if err != nil {
		return out, err
	}
	query := localMaintenanceQuery{Version: 1, Query: "source-rows", SourceIdentity: identity, Selection: "legacy-intents"}
	payload, err := localQueryPayload(query)
	if err != nil {
		return out, err
	}
	query.Query, query.Selection = "backup-image", "complete-store"
	snapshot, err := localQueryPayload(query)
	if err != nil {
		return out, err
	}
	raw, err := json.Marshal(capture.Tables)
	if err != nil {
		return out, err
	}
	out = public.MaintenanceSource{SourceID: "provider:" + identity, OwnerID: "provider", StoreID: p.ProviderNamespace, Root: s.projectRoot, Aliases: []string{}, Identity: identity, SchemaDigest: capture.SchemaDigest, LogicalDigest: capture.Fingerprint, ExportDigest: public.MaintenanceBytesDigest(raw), PreconditionsClear: true, PreconditionDigest: public.MaintenanceBytesDigest([]byte("provider-readable")), InventoryRequest: payload, SnapshotRequest: snapshot, Payload: payload}
	return out, nil
}
func localQueryPayload(query localMaintenanceQuery) (public.MaintenancePayload, error) {
	raw, err := json.Marshal(query)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	return public.MaintenancePayload{Format: "local-maintenance-query-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}, nil
}

// M0ProviderSelection is an explicit inactive composition, not ordinary storage
// routing. No native database, witness directory or SQL descriptor is accepted.
type M0ProviderSelection struct{ DBPath, ProjectRoot, Namespace string }
type M0ProviderOwner struct {
	*sqliteguard.Owner
	store    *SQLiteStore
	plan     localMaintenancePlan
	selected M0ProviderSelection
}
type m0ProviderPath struct {
	absolute, identity string
	source, parent     os.FileInfo
}
type m0CoverageSite struct{ Class, Path, Symbol, Platform, DefinitionDigest, ProofRevision string }

func providerM0Hash(value any) string {
	raw, _ := json.Marshal(value)
	return public.MaintenanceBytesDigest(raw)
}
func providerM0Unsupported(method string, p public.MaintenanceRequest) error {
	return public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", method, p.OperationID, p.Session.SessionID)
}
func m0ProviderCoverage() (sqliteguard.CoverageDeclaration, string, error) {
	d := sqliteguard.CoverageDeclaration{OwnerID: "provider", Required: []string{}, Guarded: []string{}}
	sites := map[string]bool{}
	classes := map[string]bool{}
	for _, site := range m0ProviderCoverageSites {
		key := site.Path + ":" + site.Symbol + ":" + site.Platform
		if sites[key] || site.Class != "E29" || site.Path == "" || site.Symbol == "" || !public.ValidLifecycleDigest(site.DefinitionDigest) || site.ProofRevision != "provider-m0-existing-session-v1" {
			return d, "", sqliteguard.ErrConflict
		}
		sites[key] = true
		classes[site.Class] = true
	}
	if len(classes) == 0 {
		return d, "", sqliteguard.ErrConflict
	}
	for class := range classes {
		d.Required = append(d.Required, class)
		d.Guarded = append(d.Guarded, class)
	}
	slices.Sort(d.Required)
	slices.Sort(d.Guarded)
	revision := providerM0Hash(m0ProviderCoverageSites)
	d.Revision = "m0-provider-v1:" + revision
	return d, revision, nil
}
func m0ProviderPrecondition(identity, namespace, root, observation string) (string, error) {
	_, revision, err := m0ProviderCoverage()
	if err != nil {
		return "", err
	}
	return providerM0Hash([]string{revision, identity, namespace, root, observation}), nil
}
func PreflightM0Provider(intent public.MaintenancePayload, method string, p public.MaintenanceRequest) error {
	plan, err := decodeLocalMaintenancePlan(intent, false)
	if err != nil || !providerM0CompleteVersion(plan.Version) {
		return providerM0Unsupported(method, p)
	}
	selected := plan.Mappings[0]
	if p.Session.Target != (public.MaintenanceTarget{OwnerID: "provider", StoreID: selected.DestinationNamespace, Root: selected.DestinationRoot}) || p.Session.Plan.PlanID != plan.MigrationID {
		return sqliteguard.ErrConflict
	}
	switch method {
	case public.MethodMaintenanceSessionState:
		if !p.Prepare {
			break
		}
		fallthrough
	case public.MethodMaintenanceSessionBegin, public.MethodMaintenanceSessionResume:
		prepared := method != public.MethodMaintenanceSessionState
		actual, e := decodeLocalMaintenancePlan(p.Payload, prepared)
		if e != nil || !providerM0CompleteVersion(actual.Version) || actual.MigrationID != plan.MigrationID || !reflect.DeepEqual(actual.Mappings, plan.Mappings) {
			return providerM0Unsupported(method, p)
		}
	case public.MethodMaintenanceSourceInventory, public.MethodMaintenanceSnapshot:
		if _, err = decodeLocalMaintenanceQuery(p.Payload, method); err != nil {
			return err
		}
	case public.MethodMaintenanceProgress:
		if p.Mode == "apply" {
			if len(p.Commands) != 1 {
				return sqliteguard.ErrConflict
			}
			return plan.ValidateM0Payload(p.Commands[0].Payload)
		}
		if p.Mode != "prepare" {
			return sqliteguard.ErrConflict
		}
	default:
		return providerM0Unsupported(method, p)
	}
	if len(p.Sources) > 0 || len(p.Targets) > 0 {
		if _, e := maintenance.BuildM0OwnerRegistry(p.Sources, p.Targets); e != nil {
			return errors.Join(sqliteguard.ErrConflict, e)
		}
	}
	_, err = public.EncodeMaintenanceParams(method, p)
	return err
}
func validateM0ProviderSelection(selected M0ProviderSelection, plan localMaintenancePlan) error {
	if !localMaintenanceRoot(selected.DBPath) || !localMaintenanceRoot(selected.ProjectRoot) || !localMaintenanceID(selected.Namespace) || !providerM0CompleteVersion(plan.Version) {
		return sqliteguard.ErrConflict
	}
	for _, m := range plan.Mappings {
		if m.DestinationNamespace != selected.Namespace || m.DestinationRoot != selected.ProjectRoot {
			return sqliteguard.ErrConflict
		}
	}
	return nil
}
func selectM0ProviderPath(selected M0ProviderSelection) (out m0ProviderPath, err error) {
	out.absolute = selected.DBPath
	if !localMaintenanceRoot(out.absolute) {
		return out, sqliteguard.ErrConflict
	}
	resolved, err := filepath.EvalSymlinks(out.absolute)
	if err != nil {
		return out, err
	}
	if resolved != out.absolute {
		return out, sqliteguard.ErrConflict
	}
	out.source, err = os.Stat(out.absolute)
	if err != nil {
		return out, err
	}
	out.parent, err = os.Stat(filepath.Dir(out.absolute))
	if err != nil {
		return out, err
	}
	if !out.source.Mode().IsRegular() || !out.parent.IsDir() {
		return out, sqliteguard.ErrConflict
	}
	for _, info := range []os.FileInfo{out.source, out.parent} {
		native := reflect.Indirect(reflect.ValueOf(info.Sys()))
		if !native.IsValid() || native.Kind() != reflect.Struct {
			return out, sqliteguard.ErrConflict
		}
		uid := native.FieldByName("Uid")
		if !uid.CanUint() || strconv.FormatUint(uid.Uint(), 10) != strconv.Itoa(os.Geteuid()) {
			return out, sqliteguard.ErrConflict
		}
	}
	out.identity, err = sqliteguard.FileIdentity(out.absolute)
	return out, err
}
func openM0ProviderExisting(ctx context.Context, selected M0ProviderSelection, path m0ProviderPath) (out *SQLiteStore, err error) {
	guard, err := lockSQLiteProject(path.absolute, false)
	if err != nil {
		return nil, err
	}
	defer func() { finishSQLiteProjectOpen(guard, out) }()
	// This split is the production select/open lifecycle, allowing a real stale
	// selection to refuse without a creation fallback or checkpoint hook.
	db, boundary, err := sqliteguard.Open(sqliteuri.File(path.absolute, "mode=rw"), "decision_migration_control", []string{"PRAGMA busy_timeout=5000"})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, db.Close())
		}
	}()
	db.SetMaxOpenConns(1)
	if err = db.PingContext(ctx); err != nil {
		return nil, errors.Join(sqliteguard.ErrConflict, err)
	}
	out = &SQLiteStore{db: db, dbPath: path.absolute, projectRoot: selected.ProjectRoot, maintenance: true, exportEnabled: false}
	if err = out.verifyDecisionMaintenanceOpen(); err != nil {
		return nil, err
	}
	source, e := os.Stat(path.absolute)
	if e != nil {
		return nil, e
	}
	parent, e := os.Stat(filepath.Dir(path.absolute))
	if e != nil {
		return nil, e
	}
	identity, e := sqliteguard.FileIdentity(path.absolute)
	if e != nil {
		return nil, e
	}
	if !os.SameFile(path.source, source) || !os.SameFile(path.parent, parent) || identity != path.identity {
		return nil, sqliteguard.ErrConflict
	}
	namespace, e := queueDedupNamespace(ctx, db)
	if e != nil {
		return nil, e
	}
	if namespace != selected.Namespace {
		return nil, sqliteguard.ErrConflict
	}
	boundary.Enable()
	return out, nil
}
func OpenM0Provider(ctx context.Context, selected M0ProviderSelection, payload public.MaintenancePayload) (*M0ProviderOwner, error) {
	plan, err := decodeLocalMaintenancePlan(payload, false)
	if err != nil || !providerM0CompleteVersion(plan.Version) {
		return nil, providerM0Unsupported(public.MethodMaintenanceSessionState, public.MaintenanceRequest{})
	}
	if err = validateM0ProviderSelection(selected, plan); err != nil {
		return nil, err
	}
	if _, _, err = m0ProviderCoverage(); err != nil {
		return nil, err
	}
	path, err := selectM0ProviderPath(selected)
	if err != nil {
		return nil, err
	}
	found := false
	for _, m := range plan.Mappings {
		if m.SourceIdentity == path.identity {
			if m.SourceRoot != selected.ProjectRoot {
				return nil, sqliteguard.ErrConflict
			}
			found = true
		}
	}
	if !found {
		return nil, sqliteguard.ErrConflict
	}
	store, err := openM0ProviderExisting(ctx, selected, path)
	if err != nil {
		return nil, err
	}
	h := &M0ProviderOwner{store: store, plan: plan, selected: selected}
	h.Owner = sqliteguard.NewOwner(store.db, store.completeM0Config(plan, func() *sqliteguard.Owner { return h.Owner }))
	return h, nil
}
func (h *M0ProviderOwner) Close() error { return h.store.Close() }
func (h *M0ProviderOwner) Target(ctx context.Context) (public.MaintenanceTarget, error) {
	namespace, err := queueDedupNamespace(sqliteguard.OwnerReadContext(ctx), h.store.db)
	if err != nil || namespace != h.selected.Namespace {
		return public.MaintenanceTarget{}, errors.Join(err, sqliteguard.ErrConflict)
	}
	return public.MaintenanceTarget{OwnerID: "provider", StoreID: namespace, Root: h.selected.ProjectRoot}, nil
}
func providerM0Plan(plan localMaintenancePlan, selected M0ProviderSelection) (sqliteguard.Plan, error) {
	mappings := []sqliteguard.Mapping{}
	for _, m := range plan.Mappings {
		mappings = append(mappings, sqliteguard.Mapping{SourceIdentity: m.SourceIdentity, SourceRoot: m.SourceRoot, ProviderNamespace: m.DestinationNamespace, RepoRoot: m.DestinationRoot})
	}
	digest, err := sqliteguard.MappingDigest(mappings)
	fingerprint := plan.SourceFingerprint
	if fingerprint == "" {
		fingerprint = public.MaintenanceBytesDigest(nil)
	}
	return sqliteguard.Plan{ID: plan.MigrationID, SourceFingerprint: fingerprint, MappingDigest: digest, ProviderNamespace: selected.Namespace, RepoRoot: selected.ProjectRoot, Mappings: mappings}, err
}
func providerM0Empty(p public.MaintenanceRequest, state sqliteguard.State) public.MaintenanceResult {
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
func providerM0Clear(ctx context.Context, c *sql.Conn) error {
	var busy int
	err := c.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM task_queue WHERE status='leased')+(SELECT count(*) FROM task_completion_locks)+(SELECT count(*) FROM worker_process_holds WHERE capacity_state='held' OR material_state='unknown')`).Scan(&busy)
	if err != nil {
		return err
	}
	if busy != 0 {
		return sqliteguard.ErrConflict
	}
	return nil
}
func (s *SQLiteStore) completeM0Config(plan localMaintenancePlan, owner func() *sqliteguard.Owner) sqliteguard.Config {
	config := s.migrationConfig()
	config.SourcePath = s.dbPath
	declaration, _, _ := m0ProviderCoverage()
	config.Coverage = &declaration
	raw, _ := json.Marshal(plan)
	intent := public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
	config.Preflight = func(method string, p public.MaintenanceRequest) error { return PreflightM0Provider(intent, method, p) }
	config.Quiescence = func(method string, p public.MaintenanceRequest) (err error) {
		if !s.DecisionMaintenanceHandle() {
			return providerM0Unsupported(method, p)
		}
		return providerM0Read(sqliteguard.OwnerReadContext(context.Background()), s.dbPath, func(c *sql.Conn) error { return providerM0Clear(context.Background(), c) })
	}

	config.CurrentSources = s.currentM0ProviderSources
	config.Stage = func(ctx context.Context, c *sql.Conn, state sqliteguard.State, p public.MaintenanceRequest) error {
		return s.stageM0Provider(ctx, c, state, p, owner())
	}
	config.Operate = func(ctx context.Context, c *sql.Conn, state sqliteguard.State, method string, p public.MaintenanceRequest, heads []public.MaintenanceCheckpoint) (public.MaintenanceResult, error) {
		return s.operateM0Provider(ctx, c, state, method, p, heads, owner())
	}
	return config
}
func (s *SQLiteStore) currentM0ProviderSources(ctx context.Context, c *sql.Conn, plan sqliteguard.Plan) ([]public.MaintenanceSource, error) {
	if err := checkM0ProviderRevision(plan); err != nil {
		return nil, err
	}
	if !s.DecisionMaintenanceHandle() {
		return nil, sqliteguard.ErrConflict
	}
	if err := providerM0Clear(ctx, c); err != nil {
		return nil, err
	}
	source, err := s.providerSource(ctx, c, plan)
	if err != nil {
		return nil, err
	}
	records, err := providerM0Records(ctx, c, source.Identity)
	if err != nil {
		return nil, err
	}
	evidence := []json.RawMessage{}
	rows, err := c.QueryContext(ctx, "SELECT original FROM decision_migration_receipts WHERE substr(step_id,1,24)='maintenance:m0-evidence:' ORDER BY step_id")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var raw []byte
		if err = rows.Scan(&raw); err != nil {
			break
		}
		evidence = append(evidence, bytes.Clone(raw))
	}
	err = errors.Join(err, rows.Err(), rows.Close())
	if err != nil {
		return nil, err
	}
	source.LogicalDigest = providerM0Hash([]any{source.LogicalDigest, evidence})
	source.ExportDigest = providerM0Hash(records)
	source.PreconditionDigest, err = m0ProviderPrecondition(source.Identity, plan.ProviderNamespace, plan.RepoRoot, source.LogicalDigest)
	return []public.MaintenanceSource{source}, err
}
func (h *M0ProviderOwner) Prepare(ctx context.Context, p public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	original, err := json.Marshal(h.plan)
	if err != nil {
		return out, err
	}
	intent := public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: original, Digest: public.MaintenanceBytesDigest(original)}
	if err = PreflightM0Provider(intent, public.MethodMaintenanceSessionState, p); err != nil {
		return out, err
	}
	local, err := decodeLocalMaintenancePlan(p.Payload, false)
	if err != nil {
		return out, err
	}
	if err = validateM0ProviderSelection(h.selected, local); err != nil {
		return out, err
	}
	plan, err := providerM0Plan(local, h.selected)
	if err != nil {
		return out, err
	}
	err = h.WithPreparedObservation(ctx, plan, p, func(scoped context.Context) (err error) {
		return providerM0Read(sqliteguard.OwnerReadContext(scoped), h.store.dbPath, func(c *sql.Conn) error {
			sources, err := h.store.currentM0ProviderSources(sqliteguard.OwnerReadContext(scoped), c, plan)
			if err != nil {
				return err
			}
			local.SourceFingerprint = providerM0Hash(sources)
			local.MappingDigest = plan.MappingDigest
			raw, err := json.Marshal(local)
			if err != nil {
				return err
			}
			out = providerM0Empty(p, sqliteguard.State{Phase: "available"})
			out.Prepared = true
			out.Sources = sources
			out.Payload = public.MaintenancePayload{Format: "local-maintenance-plan-v1", Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
			return nil
		})
	})
	return out, err
}
func providerM0Records(ctx context.Context, c *sql.Conn, identity string) (out []localMaintenanceRecord, err error) {
	rows, err := c.QueryContext(ctx, "SELECT pause_id,task_id,project_root,payload_version,event_json,created_at,consumed_at FROM pending_escalations ORDER BY pause_id")
	if err != nil {
		return nil, err
	}
	out = []localMaintenanceRecord{}
	for rows.Next() {
		var row localMaintenanceIntentRow
		var consumed sql.NullString
		if err = rows.Scan(&row.PauseID, &row.TaskID, &row.ProjectRoot, &row.PayloadVersion, &row.EventJSON, &row.CreatedAt, &consumed); err != nil {
			break
		}
		if consumed.Valid {
			row.ConsumedAt = &consumed.String
		}
		raw, e := json.Marshal(row)
		if e != nil {
			err = e
			break
		}
		out = append(out, localMaintenanceRecord{Version: 1, Kind: "intent", SourceIdentity: identity, SourceID: row.PauseID, Ordinal: uint64(len(out)), OriginalFormat: "local-intent-v1", OriginalBytes: raw, OriginalDigest: public.MaintenanceBytesDigest(raw)})
	}
	return out, errors.Join(err, rows.Err(), rows.Close())
}
func providerM0Result(format string, value any) (public.MaintenancePayload, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	result := localMaintenanceResult{Version: 1, ResultFormat: format, OriginalResult: raw, ResultDigest: public.MaintenanceBytesDigest(raw)}
	encoded, err := json.Marshal(result)
	return public.MaintenancePayload{Format: "local-maintenance-result-v1", Data: encoded, Digest: public.MaintenanceBytesDigest(encoded)}, err
}

// providerM0Rows serializes every row, including consumed intents. It never
// calls the pending-only operational outbox reader.
type providerM0Operation struct {
	Version     int             `json:"version"`
	Method      string          `json:"method"`
	Fingerprint string          `json:"fingerprint"`
	Request     json.RawMessage `json:"request"`
	Result      json.RawMessage `json:"result"`
}

func providerM0Source(state sqliteguard.State, id string) (public.MaintenanceSource, error) {
	if state.Plan.Maintenance != nil {
		for _, source := range state.Plan.Maintenance.Sources {
			if source.SourceID == id {
				return source, nil
			}
		}
	}
	return public.MaintenanceSource{}, sqliteguard.ErrConflict
}
func providerM0Head(heads []public.MaintenanceCheckpoint, id string) (public.MaintenanceCheckpoint, error) {
	for _, head := range heads {
		if head.SourceID == id {
			return head, nil
		}
	}
	return public.MaintenanceCheckpoint{}, sqliteguard.ErrConflict
}
func providerM0Image(image public.MaintenanceExport) string {
	return providerM0Hash([]any{1, image.Issuer, image.PlanID, image.ManifestDigest, image.SourceIdentity, image.ArtifactID, image.ArtifactDigest})
}
func providerM0View(source, tag, image string) string {
	return "m0v:" + providerM0Hash([]any{1, source, tag, image})
}
func providerM0Export(p public.MaintenanceRequest, source public.MaintenanceSource, head public.MaintenanceCheckpoint, kind string, payload public.MaintenancePayload) public.MaintenanceExport {
	return public.MaintenanceExport{Issuer: p.Session.Target, PlanID: p.Session.Plan.PlanID, ManifestDigest: p.Session.Plan.ManifestDigest, SourceID: source.SourceID, SourceIdentity: source.Identity, SnapshotID: p.SnapshotID, Kind: kind, Checkpoint: head, Payload: payload, Complete: true}
}
func providerM0Operations(ctx context.Context, c *sql.Conn, state sqliteguard.State) (out []string, err error) {
	rows, err := c.QueryContext(ctx, "SELECT step_id FROM decision_migration_receipts WHERE migration_id=? AND substr(step_id,1,22)='maintenance:operation:' ORDER BY step_id", state.Plan.ID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		if err = rows.Scan(&id); err != nil {
			break
		}
		out = append(out, id)
	}
	return out, errors.Join(err, rows.Err(), rows.Close())
}
func providerM0LoadOperation(ctx context.Context, c *sql.Conn, state sqliteguard.State, step string) (op providerM0Operation, result public.MaintenanceResult, err error) {
	var raw []byte
	var kind, target, digest string
	var epoch int64
	err = c.QueryRowContext(ctx, "SELECT epoch,kind,target_id,command_digest,original FROM decision_migration_receipts WHERE migration_id=? AND step_id=?", state.Plan.ID, step).Scan(&epoch, &kind, &target, &digest, &raw)
	if err != nil {
		return op, result, err
	}
	if err = jsonstrict.Decode(raw, &op); err != nil {
		return op, result, err
	}
	request, err := public.DecodeMaintenanceParams(op.Method, op.Request)
	if err != nil {
		return op, result, err
	}
	result, err = public.DecodeMaintenanceResponse(op.Method, request, op.Result)
	if err != nil {
		return op, result, err
	}
	expected, err := public.MaintenanceRequestDigest(op.Method, request)
	if err != nil {
		return op, result, err
	}
	if state.Plan.Maintenance == nil {
		return op, result, sqliteguard.ErrConflict
	}
	scope := state.Plan.Maintenance.Session
	if op.Version != 1 || op.Fingerprint != state.Plan.SourceFingerprint || kind != "inventory" || target != state.Plan.ID || epoch < 1 || epoch > state.Epoch || digest != expected || len(result.Receipts) != 1 || result.Receipts[0].CommandDigest != digest || result.Receipts[0].OperationID != request.OperationID || result.Session.Epoch != strconv.FormatInt(epoch, 10) || request.Session.Target != scope.Target || request.Session.Plan != scope.Plan || request.Session.SessionID != scope.SessionID || request.Session.PrincipalID != scope.PrincipalID {
		return op, result, sqliteguard.ErrConflict
	}
	return op, result, nil
}
func providerM0NeutralPages(rows maintenance.SourceRows) ([]public.MaintenancePayload, error) {
	pages := []public.MaintenancePayload{}
	for first := 0; first < len(rows.Records) || first == 0; first += 64 {
		end := min(first+64, len(rows.Records))
		page := rows
		page.RecordIDs = rows.RecordIDs[first:end]
		page.RecordFormats = rows.RecordFormats[first:end]
		page.Ordinals = rows.Ordinals[first:end]
		page.Records = rows.Records[first:end]
		payload, err := maintenance.EncodeSourceRows(page)
		if err != nil {
			return nil, err
		}
		pages = append(pages, payload)
		if end == len(rows.Records) {
			break
		}
	}
	return pages, nil
}
func providerM0NeutralRows(pages []public.MaintenancePayload) (maintenance.SourceRows, error) {
	out := maintenance.SourceRows{Version: 1, RecordFormats: []string{}, RecordIDs: []string{}, Ordinals: []uint64{}, Records: [][]byte{}}
	seen := map[string]bool{}
	for _, payload := range pages {
		rows, err := maintenance.DecodeSourceRows(payload)
		if err != nil {
			return out, err
		}
		if out.SourceID != "" && (out.SourceID != rows.SourceID || out.SchemaDigest != rows.SchemaDigest) {
			return out, sqliteguard.ErrConflict
		}
		out.SourceID = rows.SourceID
		out.SchemaDigest = rows.SchemaDigest
		for i, id := range rows.RecordIDs {
			if seen[id] || rows.Ordinals[i] != uint64(len(out.Records)) {
				return out, sqliteguard.ErrConflict
			}
			seen[id] = true
			out.RecordIDs = append(out.RecordIDs, id)
			out.RecordFormats = append(out.RecordFormats, rows.RecordFormats[i])
			out.Ordinals = append(out.Ordinals, rows.Ordinals[i])
			out.Records = append(out.Records, rows.Records[i])
		}
	}
	return out, nil
}
func providerM0Tables(ctx context.Context, c *sql.Conn) (tables []string, err error) {
	rows, err := c.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' AND name NOT IN ('decision_migration_control','decision_migration_receipts') ORDER BY name`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var name string
		if err = rows.Scan(&name); err != nil {
			break
		}
		tables = append(tables, name)
	}
	return tables, errors.Join(err, rows.Err(), rows.Close())
}
func (s *SQLiteStore) loadM0ProviderImage(ctx context.Context, c *sql.Conn, state sqliteguard.State, view string) (artifact sqliteguard.SnapshotArtifact, result public.MaintenanceResult, err error) {
	steps, err := providerM0Operations(ctx, c, state)
	if err != nil {
		return artifact, result, err
	}
	for _, step := range steps {
		op, r, e := providerM0LoadOperation(ctx, c, state, step)
		if e != nil {
			return artifact, result, e
		}
		if op.Method != public.MethodMaintenanceSnapshot {
			continue
		}
		if len(r.Exports) != 1 || len(r.Artifacts) != 1 {
			return artifact, result, sqliteguard.ErrConflict
		}
		image := r.Exports[0]
		imageID := providerM0Image(image)
		if view != providerM0View(image.SourceID, "image", imageID) && view != providerM0View(image.SourceID, "data", imageID) && view != providerM0View(image.SourceID, "session-proof", imageID) {
			continue
		}
		request, e := public.DecodeMaintenanceParams(op.Method, op.Request)
		if e != nil {
			return artifact, result, e
		}
		var raw []byte
		var kind, target, key string
		var epoch int64
		e = c.QueryRowContext(ctx, "SELECT epoch,kind,target_id,command_digest,original FROM decision_migration_receipts WHERE migration_id=? AND step_id=?", state.Plan.ID, "maintenance:artifact:"+public.MaintenanceBytesDigest([]byte(request.OperationID))).Scan(&epoch, &kind, &target, &key, &raw)
		if e != nil {
			return artifact, result, e
		}
		if e = jsonstrict.Decode(raw, &artifact); e != nil {
			return artifact, result, e
		}
		if epoch <= 0 || epoch > state.Epoch || kind != "inventory" || target != state.Plan.ID || !public.ValidLifecycleDigest(key) || artifact.Path != filepath.Join(filepath.Dir(s.dbPath), "maintenance", key, "snapshot") || image.ArtifactDigest != artifact.Digest || r.Artifacts[0].ContentDigest != artifact.Digest || r.Artifacts[0].LogicalDigest != artifact.Fingerprint || r.Artifacts[0].ArtifactID != image.ArtifactID {
			return artifact, result, sqliteguard.ErrConflict
		}
		return artifact, r, nil
	}
	return artifact, result, sqliteguard.ErrConflict
}
func (h *M0ProviderOwner) ReadM0Views(ctx context.Context, p public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	if p.OperationID != "" {
		return h.ReadSession(ctx, p)
	}
	if err = h.PreflightMaintenance(public.MethodMaintenanceSessionState, p); err != nil {
		return out, err
	}
	err = providerM0Read(sqliteguard.OwnerReadContext(ctx), h.store.dbPath, func(c *sql.Conn) error {
		state, err := h.StateOn(sqliteguard.OwnerReadContext(ctx), c)
		if err != nil {
			return err
		}
		out = providerM0Empty(p, state)
		operations, err := providerM0Operations(sqliteguard.OwnerReadContext(ctx), c, state)
		if err != nil {
			return err
		}
		type descriptor struct {
			Source public.MaintenanceSource
			View   string
		}
		views := []descriptor{}
		for _, step := range operations {
			op, r, e := providerM0LoadOperation(sqliteguard.OwnerReadContext(ctx), c, state, step)
			if e != nil {
				return e
			}
			if op.Method != public.MethodMaintenanceSnapshot {
				continue
			}
			source, e := providerM0OwnSource(state)
			if e != nil {
				return e
			}
			if r.Exports[0].SourceID != source.SourceID {
				return sqliteguard.ErrConflict
			}
			for _, tag := range []string{"data", "session-proof"} {
				if tag == "session-proof" && r.Session.Epoch != strconv.FormatInt(state.Epoch, 10) {
					continue
				}
				described := source
				if tag == "session-proof" {
					described.InventoryRequest, e = localQueryPayload(localMaintenanceQuery{Version: 1, Query: "source-rows", SourceIdentity: source.Identity, Selection: "session-proof"})
					if e != nil {
						return e
					}
				}
				views = append(views, descriptor{described, providerM0View(source.SourceID, tag, providerM0Image(r.Exports[0]))})
			}
		}
		revision := providerM0Hash(views)
		index := uint64(0)
		if p.Cursor != "" {
			prefix, number, ok := strings.Cut(p.Cursor, ":")
			if !ok || prefix != revision {
				return sqliteguard.ErrConflict
			}
			index, err = strconv.ParseUint(number, 10, 64)
			if err != nil || strconv.FormatUint(index, 10) != number {
				return sqliteguard.ErrConflict
			}
		}
		if index > uint64(len(views)) {
			return sqliteguard.ErrConflict
		}
		if index == uint64(len(views)) {
			return nil
		}
		out.Sources = []public.MaintenanceSource{views[index].Source}
		out.SnapshotID = views[index].View
		if index+1 < uint64(len(views)) {
			out.NextCursor = revision + ":" + strconv.FormatUint(index+1, 10)
		}
		return nil
	})
	return out, err
}
func (s *SQLiteStore) operateM0Provider(ctx context.Context, c *sql.Conn, state sqliteguard.State, method string, p public.MaintenanceRequest, heads []public.MaintenanceCheckpoint, owner *sqliteguard.Owner) (public.MaintenanceResult, error) {
	out := providerM0Empty(p, state)
	if owner == nil || state.Plan.Maintenance == nil {
		return out, sqliteguard.ErrConflict
	}
	local, err := decodeLocalMaintenancePlan(state.Plan.Maintenance.Payload, true)
	if err != nil {
		return out, err
	}
	if method == public.MethodMaintenanceProgress {
		if p.Mode == "prepare" {
			command, e := prepareM0ProviderCommand(local, state, p, heads)
			out.Commands = []public.MaintenanceCommand{command}
			out.SnapshotRequired = true
			for _, source := range state.Plan.Maintenance.Sources {
				out.RequiredSources = append(out.RequiredSources, source.SourceID)
			}
			return out, e
		}
		if p.Mode != "apply" || len(p.Commands) != 1 {
			return out, sqliteguard.ErrConflict
		}
		out.Payload, err = applyM0ProviderEvidence(ctx, c, state, p.Commands[0])
		return out, err
	}
	query, err := decodeLocalMaintenanceQuery(p.Payload, method)
	if err != nil {
		return out, err
	}
	source, err := providerM0Source(state, "provider:"+query.SourceIdentity)
	if err != nil {
		return out, err
	}
	own, e := providerM0OwnSource(state)
	if e != nil {
		return out, e
	}
	if source.SourceID != own.SourceID || source.Identity != own.Identity {
		return out, sqliteguard.ErrConflict
	}
	head, err := providerM0Head(heads, source.SourceID)
	if err != nil {
		return out, err
	}
	if method == public.MethodMaintenanceSnapshot {
		tables, e := providerM0Tables(ctx, c)
		if e != nil {
			return out, e
		}
		artifact, e := owner.SnapshotArtifactOn(ctx, c, state, tables, p.OperationID)
		if e != nil {
			return out, e
		}
		info, e := os.Stat(artifact.Path)
		if e != nil {
			return out, e
		}
		size := info.Size()
		if size < 0 {
			return out, sqliteguard.ErrConflict
		}
		header := public.MaintenanceArtifact{ArtifactID: "m0p:" + providerM0Hash([]string{p.OperationID, artifact.Digest}), SourceID: source.SourceID, SourceIdentity: source.Identity, Format: "sqlite-image-v1", SchemaDigest: source.SchemaDigest, LogicalDigest: artifact.Fingerprint, ContentDigest: artifact.Digest, SizeBytes: uint64(size)}
		chunk, e := artifact.ReadChunk(ctx, header, 0, p.MaxBytes)
		if e != nil {
			return out, e
		}
		exported := providerM0Export(p, source, head, "snapshot", p.Payload)
		exported.ArtifactID = header.ArtifactID
		exported.ArtifactDigest = header.ContentDigest
		imageID := providerM0Image(exported)
		exported.SnapshotID = providerM0View(source.SourceID, "image", imageID)
		exported.DatasetDigest = providerM0Hash([]any{1, source.SourceID, "image", imageID, header.ArtifactID, header.ContentDigest, head})
		out.SnapshotID = exported.SnapshotID
		out.Artifacts = []public.MaintenanceArtifact{chunk}
		out.Exports = []public.MaintenanceExport{exported}
		return out, nil
	}
	artifact, origin, err := s.loadM0ProviderImage(ctx, c, state, p.SnapshotID)
	if err != nil {
		return out, err
	}
	if _, err = artifact.ReadChunk(ctx, origin.Artifacts[0], 0, 1); err != nil {
		return out, err
	}
	err = providerM0Read(ctx, artifact.Path, func(imageConn *sql.Conn) error {
		imageID := providerM0Image(origin.Exports[0])
		tag := "data"
		if query.Selection == "session-proof" {
			tag = "session-proof"
		}
		if p.SnapshotID != providerM0View(source.SourceID, tag, imageID) {
			return sqliteguard.ErrConflict
		}
		first := uint64(0)
		if p.Cursor != "" {
			first, err = strconv.ParseUint(p.Cursor, 10, 64)
			if err != nil || strconv.FormatUint(first, 10) != p.Cursor {
				return sqliteguard.ErrConflict
			}
		}
		var payload public.MaintenancePayload
		var total, end uint64
		var commitment string
		if tag == "data" {
			pages, e := providerM0Rows(ctx, imageConn, local, p.SnapshotID)
			if e != nil {
				return e
			}
			records := []localMaintenanceRecord{}
			for _, page := range pages {
				var result localMaintenanceResult
				var batch localMaintenanceBatch
				if e = decodeLocalMaintenanceObject(page.Data, &result); e != nil {
					return e
				}
				if e = decodeLocalMaintenanceObject(result.OriginalResult, &batch); e != nil {
					return e
				}
				records = append(records, batch.Records...)
			}
			total = uint64(len(records))
			commitment = providerM0Hash(records)
			if commitment != head.ExportDigest || first > total {
				return sqliteguard.ErrConflict
			}
			end = min(first+p.Limit, total)
			payload, err = providerM0Result("source-batch-v1", localMaintenanceBatch{Version: 1, SourceIdentity: source.Identity, SnapshotID: p.SnapshotID, BatchID: "m0b:" + providerM0Hash([]any{p.SnapshotID, first, commitment}), Ordinal: first, Records: records[first:end], SourceDigest: commitment})
			if err == nil {
				err = local.ValidateM0Payload(payload)
			}
		} else {
			if e := checkM0ProviderProofImage(ctx, imageConn, owner, state); e != nil {
				return e
			}
			pages, e := providerM0ProofRows(ctx, imageConn, state)
			if e != nil {
				return e
			}
			rows, e := providerM0NeutralRows(pages)
			if e != nil {
				return e
			}
			total = uint64(len(rows.Records))
			commitment = providerM0Hash(rows)
			if first > total {
				return sqliteguard.ErrConflict
			}
			end = min(first+p.Limit, total)
			page := rows
			page.RecordIDs = rows.RecordIDs[first:end]
			page.RecordFormats = rows.RecordFormats[first:end]
			page.Ordinals = rows.Ordinals[first:end]
			page.Records = rows.Records[first:end]
			payload, err = maintenance.EncodeSourceRows(page)
		}
		if err != nil {
			return err
		}
		exported := providerM0Export(p, source, head, "records", payload)
		exported.FirstOrdinal = first
		exported.RecordCount = end - first
		exported.TotalRecords = total
		exported.Complete = end == total
		exported.DatasetDigest = providerM0Hash([]any{1, source.SourceID, tag, imageID, commitment})
		out.SnapshotID = p.SnapshotID
		out.Exports = []public.MaintenanceExport{exported}
		if !exported.Complete {
			out.NextCursor = strconv.FormatUint(end, 10)
		}
		return nil
	})
	return out, err
}
