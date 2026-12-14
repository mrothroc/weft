package escalation

import (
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
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/worker/runtimepath"

	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/sqliteguard"
)

// m0Config is owner-local. The source callbacks cannot select another store or
// table. Full session/artifact preparation is intentionally not installed here:
// public preflight must refuse the incomplete profile before any Begin.
func (s *Store) m0Config(path string) sqliteguard.Config {
	config := s.migrationConfig()
	config.SourcePath = path
	config.Coverage = &sqliteguard.CoverageDeclaration{OwnerID: "native-history", Revision: "source-effects-v1", Required: []string{"E01", "E02", "E03", "E04", "E05", "E09", "E10", "E11", "E12", "E13", "E29"}, Guarded: []string{"E01", "E02", "E03", "E04", "E05", "E11", "E13"}}
	config.CurrentSources = func(ctx context.Context, c *sql.Conn, p sqliteguard.Plan) ([]public.MaintenanceSource, error) {
		source, err := historySource(ctx, c, path, p)
		if err != nil {
			return nil, err
		}
		return []public.MaintenanceSource{source}, nil
	}
	config.Operate = func(ctx context.Context, c *sql.Conn, state sqliteguard.State, method string, p public.MaintenanceRequest, _ []public.MaintenanceCheckpoint) (public.MaintenanceResult, error) {
		if method != public.MethodMaintenanceSourceInventory {
			return public.MaintenanceResult{}, public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", method, p.OperationID, p.Session.SessionID)
		}
		query, err := maintenance.DecodeSourceQuery(p.Payload)
		if err != nil {
			return public.MaintenanceResult{}, err
		}
		if query.Representation != "rows" {
			return public.MaintenanceResult{}, public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", method, p.OperationID, p.Session.SessionID)
		}
		source, err := historySource(ctx, c, path, state.Plan)
		if err != nil {
			return public.MaintenanceResult{}, err
		}
		if query.SourceID != source.SourceID {
			return public.MaintenanceResult{}, sqliteguard.ErrConflict
		}
		// Row export assembly and artifact retention belong to the complete profile.
		// Return only source facts here; no digest certifies backup coverage.
		return public.MaintenanceResult{Version: 1, Session: p.Session, Phase: state.Phase, Sources: []public.MaintenanceSource{source}, Receipts: []public.MaintenanceReceipt{}, Checkpoints: []public.MaintenanceCheckpoint{}, Commands: []public.MaintenanceCommand{}, RequiredSources: []string{}, Artifacts: []public.MaintenanceArtifact{}, Exports: []public.MaintenanceExport{}, Payload: p.Payload}, nil
	}
	return config
}

func historySource(ctx context.Context, c *sql.Conn, path string, p sqliteguard.Plan) (out public.MaintenanceSource, err error) {
	identity, err := sqliteguard.FileIdentity(path)
	if err != nil {
		return out, err
	}
	var root string
	for _, mapping := range p.Mappings {
		if mapping.SourceIdentity == identity {
			if root != "" {
				return out, sqliteguard.ErrConflict
			}
			root = mapping.SourceRoot
		}
	}
	if root == "" {
		return out, sqliteguard.ErrConflict
	}
	capture, err := sqliteguard.CaptureSourceOn(ctx, c, []string{HistoryTableName, MetadataTableName})
	if err != nil {
		return out, err
	}
	id := "history:" + identity
	inventory, err := maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: id, Representation: "rows"})
	if err != nil {
		return out, err
	}
	snapshot, err := maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: id, Representation: "image"})
	if err != nil {
		return out, err
	}
	// Export digest describes the retained logical capture, not a physical backup.
	raw, err := json.Marshal(capture.Tables)
	if err != nil {
		return out, err
	}
	out = public.MaintenanceSource{SourceID: id, OwnerID: "native-history", StoreID: identity, Root: root, Aliases: []string{}, Identity: identity, SchemaDigest: capture.SchemaDigest, LogicalDigest: capture.Fingerprint, ExportDigest: public.MaintenanceBytesDigest(raw), PreconditionsClear: true, PreconditionDigest: public.MaintenanceBytesDigest([]byte("history-readable")), InventoryRequest: inventory, SnapshotRequest: snapshot, Payload: inventory}
	return out, nil
}

// DecodeM0Plan validates the native complete profile without opening storage.
// A prepared session cannot be smuggled into the operator's immutable plan.
func DecodeM0Plan(payload public.MaintenancePayload) (plan sqliteguard.Plan, err error) {
	if payload.Format != "native-maintenance-m0-plan-v2" || payload.Data == nil || len(payload.Data) > 1<<20 || payload.Digest != public.MaintenanceBytesDigest(payload.Data) {
		return plan, sqliteguard.ErrConflict
	}
	if err = jsonstrict.Decode(payload.Data, &plan, jsonstrict.WithMaxBytes(1<<20), jsonstrict.WithMaxDepth(32)); err != nil {
		return plan, err
	}
	if plan.Maintenance != nil || !public.ValidLifecycleID(plan.ID) || !public.ValidLifecycleID(plan.ProviderNamespace) || !public.ValidLifecycleDigest(plan.SourceFingerprint) || !filepath.IsAbs(plan.RepoRoot) || filepath.Clean(plan.RepoRoot) != plan.RepoRoot || len(plan.Mappings) == 0 || len(plan.Mappings) > 64 {
		return plan, sqliteguard.ErrConflict
	}
	seen := map[string]bool{}
	for _, mapping := range plan.Mappings {
		if !public.ValidLifecycleID(mapping.SourceIdentity) || seen[mapping.SourceIdentity] || !public.ValidLifecycleID(mapping.ProviderNamespace) || !filepath.IsAbs(mapping.SourceRoot) || filepath.Clean(mapping.SourceRoot) != mapping.SourceRoot || !filepath.IsAbs(mapping.RepoRoot) || filepath.Clean(mapping.RepoRoot) != mapping.RepoRoot {
			return plan, sqliteguard.ErrConflict
		}
		seen[mapping.SourceIdentity] = true
	}
	digest, e := sqliteguard.MappingDigest(plan.Mappings)
	if e != nil {
		return plan, e
	}
	if digest != plan.MappingDigest {
		return plan, sqliteguard.ErrConflict
	}
	return plan, nil
}

// M0Observation is owner-produced data. Pages are never accepted as RPC scope
// authority; the live ad hoc port carries the actual inspected original bytes.
type M0Observation struct {
	Source         public.MaintenanceSource
	Pages          []public.MaintenancePayload
	EvidenceDigest string
	Total          uint64
}
type M0NativePorts struct {
	Admission  func(context.Context, string, sqliteguard.Plan) (M0Observation, error)
	Adhoc      func(context.Context, sqliteguard.Plan) (M0Observation, error)
	Quiescence func(string, public.MaintenanceRequest) error
}
type M0NativeOwner struct {
	*OwnerMigrationHandle
	store *Store
	path  string
	plan  sqliteguard.Plan
	ports M0NativePorts
}
type m0CoverageSite struct{ Class, Path, Symbol, Platform, DefinitionDigest, ProofRevision string }

func m0Unsupported(method string, p public.MaintenanceRequest) error {
	return public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", method, p.OperationID, p.Session.SessionID)
}
func m0NativeCoverage() (sqliteguard.CoverageDeclaration, string, error) {
	d := sqliteguard.CoverageDeclaration{OwnerID: "native-history", Required: []string{}, Guarded: []string{}}
	covered := map[string]bool{}
	sites := map[string]bool{}
	for _, site := range m0NativeCoverageSites {
		key := site.Path + ":" + site.Symbol + ":" + site.Platform
		if sites[key] || site.Class != "E29" || site.Path == "" || site.Symbol == "" || !public.ValidLifecycleDigest(site.DefinitionDigest) || site.ProofRevision != "native-m0-session-artifact-v1" {
			return d, "", sqliteguard.ErrConflict
		}
		sites[key] = true
		covered[site.Class] = true
	}
	for class := range covered {
		d.Required = append(d.Required, class)
		d.Guarded = append(d.Guarded, class)
	}
	slices.Sort(d.Required)
	slices.Sort(d.Guarded)
	commitment := m0Hash(m0NativeCoverageSites)
	d.Revision = "m0-source-v1:" + commitment
	if len(covered) == 0 {
		return d, "", sqliteguard.ErrConflict
	}
	return d, commitment, nil
}
func m0NativePrecondition(identity, namespace, root, observation string) (string, error) {
	_, revision, err := m0NativeCoverage()
	if err != nil {
		return "", err
	}
	return m0Hash([]string{revision, identity, namespace, root, observation}), nil
}
func (s *Store) completeM0Config(path string, payload public.MaintenancePayload, ports M0NativePorts, owner func() *sqliteguard.Owner) sqliteguard.Config {
	c := s.migrationConfig()
	c.SourcePath = path
	declaration, _, _ := m0NativeCoverage()
	c.Coverage = &declaration
	c.Preflight = func(method string, p public.MaintenanceRequest) error {
		if err := validateM0NativePorts(ports); err != nil {
			return err
		}
		return PreflightM0Profile(payload, method, p)
	}
	c.Quiescence = ports.Quiescence
	c.Verify = func(ctx context.Context, conn *sql.Conn, p sqliteguard.Plan) error {
		return s.verifyM0Native(ctx, conn, path, ports, p)
	}
	c.CurrentSources = func(ctx context.Context, conn *sql.Conn, p sqliteguard.Plan) ([]public.MaintenanceSource, error) {
		return s.currentM0Sources(ctx, conn, path, ports, p)
	}
	c.Stage = func(ctx context.Context, conn *sql.Conn, state sqliteguard.State, p public.MaintenanceRequest) error {
		return s.stageM0(ctx, conn, state, p, owner())
	}
	c.Operate = func(ctx context.Context, conn *sql.Conn, state sqliteguard.State, method string, p public.MaintenanceRequest, heads []public.MaintenanceCheckpoint) (public.MaintenanceResult, error) {
		return s.operateM0(ctx, conn, state, method, p, heads, owner(), ports)
	}
	return c
}
func (s *Store) verifyM0Native(ctx context.Context, c *sql.Conn, path string, _ M0NativePorts, p sqliteguard.Plan) error {
	identity, err := sqliteguard.FileIdentity(path)
	if err != nil {
		return err
	}
	found := false
	for _, m := range p.Mappings {
		if m.SourceIdentity == identity && m.ProviderNamespace == p.ProviderNamespace && m.RepoRoot == p.RepoRoot {
			found = true
		}
	}
	if !found {
		return sqliteguard.ErrConflict
	}
	var version string
	if err = c.QueryRowContext(ctx, "SELECT value FROM "+MetadataTableName+" WHERE key='schema_version'").Scan(&version); err != nil {
		return err
	}
	if version != strconv.Itoa(SchemaVersion) {
		return sqliteguard.ErrConflict
	}
	return nil
}
func (s *Store) currentM0Sources(ctx context.Context, c *sql.Conn, path string, ports M0NativePorts, p sqliteguard.Plan) ([]public.MaintenanceSource, error) {
	if err := checkM0SourceRevision(p); err != nil {
		return nil, err
	}
	h, err := historySource(ctx, c, path, p)
	if err != nil {
		return nil, err
	}
	history, err := historyM0Pages(ctx, c, h)
	if err != nil {
		return nil, err
	}
	h = history.Source
	a, err := ports.Admission(ctx, "", p)
	if err != nil {
		return nil, err
	}
	w, err := ports.Adhoc(ctx, p)
	if err != nil {
		return nil, err
	}
	identity := h.Identity
	a.Source.SourceID = "admission:" + identity
	w.Source.SourceID = "adhoc:" + identity
	for _, o := range []*M0Observation{&a, &w} {
		o.Source.OwnerID = h.OwnerID
		o.Source.StoreID = h.StoreID
		o.Source.Root = h.Root
		o.Source.Identity = identity
		o.Source.Aliases = []string{}
		if !o.Source.PreconditionsClear {
			return nil, sqliteguard.ErrConflict
		}
	}
	if len(a.Pages) == 0 {
		return nil, sqliteguard.ErrConflict
	}
	ar, err := m0Records(a.Pages)
	if err != nil {
		return nil, err
	}
	if ar.SourceID != a.Source.SourceID {
		return nil, sqliteguard.ErrConflict
	}
	a.Source.ExportDigest = m0Dataset(ar)
	if len(w.Pages) > 0 {
		wr, e := m0Records(w.Pages)
		if e != nil {
			return nil, e
		}
		if wr.SourceID != w.Source.SourceID {
			return nil, sqliteguard.ErrConflict
		}
		w.Source.ExportDigest = m0Dataset(wr)
		w.Source.Payload, err = m0WitnessReference(w.Source, w.EvidenceDigest, w.Pages[0].Digest, uint64(len(w.Pages[0].Data)))
		if err != nil {
			return nil, err
		}
	} else {
		if p.Maintenance == nil {
			return nil, sqliteguard.ErrConflict
		}
		found := false
		for _, frozen := range p.Maintenance.Sources {
			if frozen.SourceID == w.Source.SourceID {
				inspection, _, _, e := DecodeM0WitnessReference(frozen.Payload)
				if e != nil || inspection != w.EvidenceDigest {
					return nil, sqliteguard.ErrConflict
				}
				w.Source = frozen
				if _, e = readRetainedM0Witness(ctx, c, p, frozen); e != nil {
					return nil, e
				}
				found = true
			}
		}
		if !found {
			return nil, sqliteguard.ErrConflict
		}
	}
	result := []public.MaintenanceSource{h, a.Source, w.Source}
	for i := range result {
		inventory, e := maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: result[i].SourceID, Representation: "rows"})
		if e != nil {
			return nil, e
		}
		snapID := result[i].SourceID
		if i == 1 {
			snapID = h.SourceID
		}
		snapshot, e := maintenance.EncodeSourceQuery(maintenance.SourceQuery{Version: 1, SourceID: snapID, Representation: "image"})
		if e != nil {
			return nil, e
		}
		result[i].InventoryRequest = inventory
		result[i].SnapshotRequest = snapshot
		if i != 2 {
			result[i].Payload = inventory
		}
		observation := result[i].LogicalDigest
		if i == 2 {
			observation = m0Hash([]string{w.EvidenceDigest, result[i].Payload.Digest})
		}
		result[i].PreconditionDigest, err = m0NativePrecondition(identity, p.ProviderNamespace, p.RepoRoot, observation)
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}
func (h *M0NativeOwner) Prepare(ctx context.Context, p public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	if !p.Prepare {
		return out, sqliteguard.ErrConflict
	}
	plan, err := DecodeM0Plan(p.Payload)
	if err != nil {
		return out, err
	}
	err = h.WithPreparedObservation(ctx, plan, p, func(scoped context.Context) error {
		db, e := sql.Open("sqlite", sqliteuri.File(h.path, "mode=ro&_pragma=query_only(1)"))
		if e != nil {
			return e
		}
		defer func() { err = errors.Join(err, db.Close()) }()
		c, e := db.Conn(scoped)
		if e != nil {
			return e
		}
		defer func() { err = errors.Join(err, c.Close()) }()
		if _, e = c.ExecContext(scoped, "BEGIN"); e != nil {
			return e
		}
		defer func() { _, _ = c.ExecContext(context.WithoutCancel(scoped), "ROLLBACK") }()
		sources, e := h.store.currentM0Sources(scoped, c, h.path, h.ports, plan)
		if e != nil {
			return e
		}
		plan.SourceFingerprint = m0Hash(sources)
		raw, e := json.Marshal(plan)
		if e != nil {
			return e
		}
		out = m0Empty(p, sqliteguard.State{Phase: "available"})
		out.Prepared = true
		out.Sources = sources
		out.Payload = public.MaintenancePayload{Format: p.Payload.Format, Data: raw, Digest: public.MaintenanceBytesDigest(raw)}
		out.Session.Plan.Digest = out.Payload.Digest
		return nil
	})
	return out, err
}

type m0Operation struct {
	Version     int             `json:"version"`
	Method      string          `json:"method"`
	Fingerprint string          `json:"fingerprint"`
	Request     json.RawMessage `json:"request"`
	Result      json.RawMessage `json:"result"`
}

func loadM0WitnessArtifact(ctx context.Context, c *sql.Conn, state sqliteguard.State, operation string) (a sqliteguard.SnapshotArtifact, r public.MaintenanceResult, err error) {
	_, r, err = loadM0Operation(ctx, c, state, operation)
	if err != nil {
		return a, r, err
	}
	var raw []byte
	var key, kind, target string
	var epoch int64
	err = c.QueryRowContext(ctx, "SELECT original,command_digest,kind,target_id,epoch FROM escalation_owner_receipts WHERE migration_id=? AND step_id=?", state.Plan.ID, "maintenance:artifact:"+public.MaintenanceBytesDigest([]byte(operation))).Scan(&raw, &key, &kind, &target, &epoch)
	if err != nil {
		return a, r, err
	}
	if err = jsonstrict.Decode(raw, &a); err != nil {
		return a, r, err
	}
	path, e := m0DatabasePath(ctx, c)
	if e != nil {
		return a, r, e
	}
	if kind != "inventory" || target != state.Plan.ID || epoch <= 0 || epoch > state.Epoch || !public.ValidLifecycleDigest(key) || a.Path != filepath.Join(filepath.Dir(path), "maintenance", key, "snapshot") || len(r.Artifacts) != 1 || len(r.Exports) != 1 || r.Artifacts[0].ContentDigest != a.Digest || r.Artifacts[0].LogicalDigest != a.Fingerprint || r.Exports[0].ArtifactDigest != a.Digest {
		return a, r, sqliteguard.ErrConflict
	}
	return a, r, nil
}
func publishM0WitnessArtifact(ctx context.Context, c *sql.Conn, state sqliteguard.State, p public.MaintenanceRequest, source public.MaintenanceSource, original public.MaintenancePayload) (a sqliteguard.SnapshotArtifact, header public.MaintenanceArtifact, err error) {
	if !sqliteguard.PreparedObservationMatches(ctx, sourcePathForM0(ctx, c)) || state.Plan.Maintenance == nil || p.Session.SessionID != state.Plan.Maintenance.Session.SessionID {
		return a, header, sqliteguard.ErrConflict
	}
	if _, err = maintenance.DecodeSourceRows(original); err != nil {
		return a, header, err
	}
	_, expected, size, err := DecodeM0WitnessReference(source.Payload)
	if err != nil || expected != original.Digest || size != uint64(len(original.Data)) {
		return a, header, sqliteguard.ErrConflict
	}
	path, err := m0DatabasePath(ctx, c)
	if err != nil {
		return a, header, err
	}
	key := m0Hash([]any{"m0-witness", state.Plan, p.Session.SessionID, state.Epoch, source.Identity, p.OperationID, original.Digest})
	directory := filepath.Join(filepath.Dir(path), "maintenance", key)
	if err = runtimepath.EnsurePrivateDirectory(directory); err != nil {
		return a, header, err
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return a, header, err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	a.Path = filepath.Join(directory, "snapshot")
	a.Digest = original.Digest
	a.Fingerprint = source.ExportDigest
	header = public.MaintenanceArtifact{ArtifactID: "m0w:" + key, SourceID: source.SourceID, SourceIdentity: source.Identity, Format: maintenance.SourceRowsFormat, SchemaDigest: source.SchemaDigest, LogicalDigest: a.Fingerprint, ContentDigest: a.Digest, SizeBytes: uint64(len(original.Data))}
	file, err := root.OpenFile("pending", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return a, header, err
	}
	defer func() { _ = root.Remove("pending") }()
	_, writeErr := file.Write(original.Data)
	err = errors.Join(writeErr, file.Sync(), file.Close())
	if err != nil {
		return a, header, err
	}
	if err = root.Link("pending", "snapshot"); err != nil {
		return a, header, err
	}
	dir, err := root.Open(".")
	if err != nil {
		return a, header, err
	}
	err = errors.Join(dir.Sync(), dir.Close())
	if err != nil {
		return a, header, err
	}
	a.Identity, err = sqliteguard.FileIdentity(a.Path)
	if err != nil {
		return a, header, err
	}
	if _, err = a.ReadChunk(ctx, header, 0, min(uint64(16384), size)); err != nil {
		return a, header, err
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return a, header, err
	}
	_, err = c.ExecContext(ctx, "INSERT INTO escalation_owner_receipts(migration_id,step_id,epoch,kind,target_id,command_digest,original) VALUES(?,?,?,?,?,?,?)", state.Plan.ID, "maintenance:artifact:"+public.MaintenanceBytesDigest([]byte(p.OperationID)), state.Epoch, "inventory", state.Plan.ID, key, raw)
	return a, header, err
}
func sourcePathForM0(ctx context.Context, c *sql.Conn) string {
	path, _ := m0DatabasePath(ctx, c)
	return path
}
func snapshotM0Witness(ctx context.Context, c *sql.Conn, state sqliteguard.State, p public.MaintenanceRequest, source public.MaintenanceSource, original public.MaintenancePayload) (public.MaintenanceResult, error) {
	a, header, err := publishM0WitnessArtifact(ctx, c, state, p, source, original)
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	chunk, err := a.ReadChunk(ctx, header, 0, p.MaxBytes)
	if err != nil {
		return public.MaintenanceResult{}, err
	}
	out := m0Empty(p, state)
	out.Artifacts = []public.MaintenanceArtifact{chunk}
	out.SnapshotID = m0View(source.SourceID, "witness-image", m0Image(p.Session, header))
	return out, nil
}
func (s *Store) operateM0(ctx context.Context, c *sql.Conn, state sqliteguard.State, method string, p public.MaintenanceRequest, heads []public.MaintenanceCheckpoint, owner *sqliteguard.Owner, ports M0NativePorts) (public.MaintenanceResult, error) {
	out := m0Empty(p, state)
	if owner == nil {
		return out, sqliteguard.ErrConflict
	}
	if method == public.MethodMaintenanceProgress {
		if p.Mode == "prepare" {
			command, err := prepareM0NativeCommand(state, p, heads)
			out.Commands = []public.MaintenanceCommand{command}
			out.RequiredSources = []string{}
			for _, source := range state.Plan.Maintenance.Sources {
				out.RequiredSources = append(out.RequiredSources, source.SourceID)
			}
			out.SnapshotRequired = true
			return out, err
		}
		if len(p.Commands) != 1 {
			return out, sqliteguard.ErrConflict
		}
		payload, err := applyM0NativeEvidence(ctx, c, state, p.Commands[0])
		out.Payload = payload
		return out, err
	}
	query, err := maintenance.DecodeSourceQuery(p.Payload)
	if err != nil {
		return out, err
	}
	id := strings.TrimPrefix(query.SourceID, "session-proof:")
	source, err := m0Source(state, id)
	if err != nil {
		return out, err
	}
	head, err := m0Head(heads, id)
	if err != nil {
		return out, err
	}
	if method == public.MethodMaintenanceSnapshot {
		if query.Representation != "image" {
			return out, sqliteguard.ErrConflict
		}
		if strings.HasPrefix(id, "adhoc:") {
			observation, e := ports.Adhoc(ctx, state.Plan)
			if e != nil {
				return out, e
			}
			original, e := validateM0WitnessObservation(observation, source)
			if e != nil {
				return out, e
			}
			out, err = snapshotM0Witness(ctx, c, state, p, source, original)
		} else {
			if !strings.HasPrefix(id, "history:") {
				return out, sqliteguard.ErrConflict
			}
			a, e := owner.SnapshotArtifactOn(ctx, c, state, []string{HistoryTableName, MetadataTableName}, p.OperationID)
			if e != nil {
				return out, e
			}
			if e = verifyM0NativeWitnessImage(ctx, c, state, a.Path); e != nil {
				return out, e
			}
			header := public.MaintenanceArtifact{ArtifactID: "m0i:" + m0Hash([]string{p.OperationID, a.Digest}), SourceID: id, SourceIdentity: source.Identity, Format: "sqlite-image-v1", SchemaDigest: source.SchemaDigest, LogicalDigest: a.Fingerprint, ContentDigest: a.Digest}
			info, e := os.Stat(a.Path)
			if e != nil {
				return out, e
			}
			size := info.Size()
			if size < 0 {
				return out, sqliteguard.ErrConflict
			}
			header.SizeBytes = uint64(size)
			chunk, e := a.ReadChunk(ctx, header, 0, p.MaxBytes)
			if e != nil {
				return out, e
			}
			out.Artifacts = []public.MaintenanceArtifact{chunk}
			out.SnapshotID = m0View(id, "image", m0Image(p.Session, header))
			image, e := sql.Open("sqlite", sqliteuri.File(a.Path, "mode=ro&_pragma=query_only(1)"))
			if e != nil {
				return out, e
			}
			imageConn, e := image.Conn(ctx)
			if e != nil {
				return out, errors.Join(e, image.Close())
			}
			captured, e := historyM0Pages(ctx, imageConn, source)
			e = errors.Join(e, imageConn.Close(), image.Close())
			if e != nil {
				return out, e
			}
			if captured.Source.ExportDigest != head.ExportDigest {
				return out, sqliteguard.ErrConflict
			}
			admission, e := ports.Admission(ctx, a.Path, state.Plan)
			if e != nil {
				return out, e
			}
			ar, e := m0Records(admission.Pages)
			if e != nil {
				return out, e
			}
			ah, e := m0Head(heads, "admission:"+source.Identity)
			if e != nil || m0Dataset(ar) != ah.ExportDigest {
				return out, sqliteguard.ErrConflict
			}
		}
		if err != nil {
			return out, err
		}
		exported := m0Export(p, source, head, out.SnapshotID, "snapshot", p.Payload)
		exported.ArtifactID = out.Artifacts[0].ArtifactID
		exported.ArtifactDigest = out.Artifacts[0].ContentDigest
		exported.DatasetDigest = m0Hash([]any{out.Artifacts[0].ArtifactID, exported.ArtifactDigest, head})
		out.Exports = []public.MaintenanceExport{exported}
		return out, nil
	}
	if method != public.MethodMaintenanceSourceInventory || query.Representation != "rows" {
		return out, m0Unsupported(method, p)
	}
	a, origin, err := loadM0NativeImage(ctx, c, state, p.SnapshotID)
	if err != nil {
		return out, err
	}
	if strings.HasPrefix(id, "adhoc:") {
		capsule, e := witnessM0Transport(ctx, owner, state, p, origin.Exports[0])
		out.SnapshotID = p.SnapshotID
		out.Exports = []public.MaintenanceExport{capsule}
		return out, e
	}
	image, err := sql.Open("sqlite", sqliteuri.File(a.Path, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return out, err
	}
	imageConn, err := image.Conn(ctx)
	if err != nil {
		return out, errors.Join(err, image.Close())
	}
	var data M0Observation
	if query.SourceID != id {
		err = checkM0ProofImage(ctx, imageConn, owner, state)
		if err == nil {
			data, err = nativeM0ProofPages(ctx, imageConn, state, source)
		}
	} else if strings.HasPrefix(id, "history:") {
		data, err = historyM0Pages(ctx, imageConn, source)
	} else if strings.HasPrefix(id, "admission:") {
		data, err = ports.Admission(ctx, a.Path, state.Plan)
	} else {
		err = sqliteguard.ErrConflict
	}
	err = errors.Join(err, imageConn.Close(), image.Close())
	if err != nil {
		return out, err
	}
	all, err := m0Records(data.Pages)
	if err != nil {
		return out, err
	}
	page, first, end, err := m0RowsPage(all, p.Cursor, p.Limit)
	if err != nil {
		return out, err
	}
	payload, err := maintenance.EncodeSourceRows(page)
	if err != nil {
		return out, err
	}
	tag := "data"
	if query.SourceID != id {
		tag = "session-proof"
	}
	imageID := m0Image(origin.Session, origin.Artifacts[0])
	if p.SnapshotID != m0View(id, tag, imageID) {
		return out, sqliteguard.ErrConflict
	}
	if tag == "data" && m0Dataset(all) != head.ExportDigest {
		return out, sqliteguard.ErrConflict
	}
	exported := m0Export(p, source, head, p.SnapshotID, "records", payload)
	exported.FirstOrdinal = first
	exported.RecordCount = end - first
	exported.TotalRecords = uint64(len(all.Records))
	exported.Complete = end == exported.TotalRecords
	if !exported.Complete {
		out.NextCursor = strconv.FormatUint(end, 10)
	}
	exported.DatasetDigest = m0Hash([]any{1, id, tag, imageID, m0Dataset(all)})
	out.SnapshotID = p.SnapshotID
	out.Exports = []public.MaintenanceExport{exported}
	return out, nil
}
func (s *Store) stageM0(ctx context.Context, c *sql.Conn, state sqliteguard.State, p public.MaintenanceRequest, owner *sqliteguard.Owner) error {
	if owner == nil {
		return sqliteguard.ErrConflict
	}
	return owner.StageExportsOn(ctx, c, state, p, func(inputs []public.MaintenanceExport) error { return validateM0NativeInputs(state, inputs) })
}
func validateM0NativeInputs(state sqliteguard.State, inputs []public.MaintenanceExport) error {
	if state.Plan.Maintenance == nil || len(inputs) == 0 {
		return sqliteguard.ErrConflict
	}
	registry, err := maintenance.BuildM0OwnerRegistry(state.Plan.Maintenance.Sources, state.Plan.Maintenance.Targets)
	if err != nil {
		return errors.Join(sqliteguard.ErrConflict, err)
	}
	grouped, allRows, err := m0StagedViews(inputs)
	if err != nil {
		return err
	}
	inputs = grouped
	images := map[maintenance.M0OwnerKey]public.MaintenanceExport{}
	seen := map[string]bool{}
	for _, input := range inputs {
		source, err := m0Source(state, input.SourceID)
		if err != nil {
			return err
		}
		if input.SourceIdentity != source.Identity || input.Issuer.OwnerID != source.OwnerID || input.Issuer.StoreID != source.StoreID || input.Issuer.Root != source.Root || input.PlanID != state.Plan.ID || input.ManifestDigest != state.Plan.Maintenance.Session.Plan.ManifestDigest || input.Payload.Digest != public.MaintenanceBytesDigest(input.Payload.Data) || !input.Complete {
			return sqliteguard.ErrConflict
		}
		key := input.SourceID + ":" + input.SnapshotID
		if seen[key] {
			return sqliteguard.ErrConflict
		}
		seen[key] = true
		if input.Kind == "snapshot" && !strings.HasPrefix(input.SourceID, "adhoc:") {
			image := m0Hash([]any{1, input.Issuer, input.PlanID, input.ManifestDigest, input.SourceIdentity, input.ArtifactID, input.ArtifactDigest})
			if input.SnapshotID != m0View(input.SourceID, "image", image) {
				return sqliteguard.ErrConflict
			}
			key := maintenance.M0OwnerKey{OwnerID: source.OwnerID, AttachmentIdentity: source.Identity}
			owner, e := registry.OwnerFor(source.SourceID)
			if e != nil || owner.ImageSourceID != source.SourceID || images[key].SourceID != "" {
				return errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "owner_duplicate", Slot: -1})
			}
			images[key] = input
		}
	}
	if len(images) != len(registry.Owners()) {
		return errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "owner_missing", Slot: -1})
	}
	for _, owner := range registry.Owners() {
		if images[owner.Key].SourceID == "" {
			return errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "owner_missing", Slot: -1})
		}
	}
	required := map[string]bool{}
	for _, source := range state.Plan.Maintenance.Sources {
		image, ok := images[maintenance.M0OwnerKey{OwnerID: source.OwnerID, AttachmentIdentity: source.Identity}]
		if !ok {
			return sqliteguard.ErrConflict
		}
		imageID := m0Hash([]any{1, image.Issuer, image.PlanID, image.ManifestDigest, image.SourceIdentity, image.ArtifactID, image.ArtifactDigest})
		tag := "data"
		if strings.HasPrefix(source.SourceID, "adhoc:") {
			tag = "witness-transport"
		}
		required[source.SourceID+":"+m0View(source.SourceID, tag, imageID)] = false
		if strings.HasPrefix(source.SourceID, "history:") || source.OwnerID != "native-history" {
			required[source.SourceID+":"+m0View(source.SourceID, "session-proof", imageID)] = false
		}
	}
	proofs := []maintenance.M0ProofView{}
	for _, input := range inputs {
		key := input.SourceID + ":" + input.SnapshotID
		if _, ok := required[key]; !ok {
			continue
		}
		source, e := m0Source(state, input.SourceID)
		if e != nil {
			return e
		}
		image := images[maintenance.M0OwnerKey{OwnerID: source.OwnerID, AttachmentIdentity: source.Identity}]
		if input.Kind == "records" && input.SnapshotID == m0View(input.SourceID, "session-proof", m0ImageForExport(image)) {
			rows, ok := allRows[key]
			if !ok {
				return sqliteguard.ErrConflict
			}
			proofs = append(proofs, maintenance.M0ProofView{Image: image, Export: input, Rows: rows})
		}
	}
	slots, err := maintenance.DecodeM0EpochVector(registry, state.Plan.Maintenance.Session, proofs)
	if err != nil {
		return errors.Join(sqliteguard.ErrConflict, err)
	}
	byOwner := map[maintenance.M0OwnerKey]maintenance.M0EpochSlot{}
	for _, slot := range slots {
		byOwner[slot.Owner.Key] = slot
		if slot.Session.Target == state.Plan.Maintenance.Session.Target {
			expected := state.Plan.Maintenance.Session
			expected.Epoch = strconv.FormatInt(state.Epoch, 10)
			if e := maintenance.CheckM0IssuerSession(slot, expected); e != nil {
				return errors.Join(sqliteguard.ErrConflict, e)
			}
		}
	}
	for _, input := range inputs {
		key := input.SourceID + ":" + input.SnapshotID
		if _, ok := required[key]; !ok {
			if input.Kind == "snapshot" && !strings.HasPrefix(input.SourceID, "adhoc:") {
				continue
			}
			return sqliteguard.ErrConflict
		}
		required[key] = true
		if strings.HasPrefix(input.SourceID, "adhoc:") {
			if input.Kind != "snapshot" {
				return sqliteguard.ErrConflict
			}
			responses, original, err := decodeM0WitnessBundle(input.Payload)
			if err != nil {
				return err
			}
			key := maintenance.M0OwnerKey{OwnerID: input.Issuer.OwnerID, AttachmentIdentity: input.SourceIdentity}
			basis, e := m0WitnessBasis(state, byOwner[key])
			if e != nil {
				return e
			}
			if err = validateM0WitnessBindings(basis, input, images[key], responses, original); err != nil {
				return err
			}
			continue
		}
		if input.Kind != "records" || input.FirstOrdinal != 0 || input.RecordCount != input.TotalRecords {
			return sqliteguard.ErrConflict
		}
		image := images[maintenance.M0OwnerKey{OwnerID: input.Issuer.OwnerID, AttachmentIdentity: input.SourceIdentity}]
		imageID := m0Hash([]any{1, image.Issuer, image.PlanID, image.ManifestDigest, image.SourceIdentity, image.ArtifactID, image.ArtifactDigest})
		dataView := m0View(input.SourceID, "data", imageID) == input.SnapshotID
		if input.Payload.Format == maintenance.SourceRowsFormat {
			rows, ok := allRows[key]
			if !ok || rows.SourceID != input.SourceID || uint64(len(rows.Records)) != input.TotalRecords {
				return sqliteguard.ErrConflict
			}
			tag := "session-proof"
			if dataView {
				tag = "data"
				if m0Dataset(rows) != input.Checkpoint.ExportDigest {
					return sqliteguard.ErrConflict
				}
			}
			if input.DatasetDigest != m0Hash([]any{1, input.SourceID, tag, imageID, m0Dataset(rows)}) {
				return sqliteguard.ErrConflict
			}
		} else if input.Issuer.OwnerID == "native-history" || !dataView {
			return sqliteguard.ErrConflict
		}
	}
	for _, complete := range required {
		if !complete {
			return sqliteguard.ErrConflict
		}
	}
	return nil
}

func applyM0NativeEvidence(ctx context.Context, c *sql.Conn, state sqliteguard.State, command public.MaintenanceCommand) (public.MaintenancePayload, error) {
	rows, err := maintenance.DecodeSourceRows(command.Payload)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	if len(rows.Records) != 1 || !slices.Equal(rows.RecordFormats, []string{"maintenance-exports"}) {
		return public.MaintenancePayload{}, sqliteguard.ErrConflict
	}
	var inputs []public.MaintenanceExport
	if err = jsonstrict.Decode(rows.Records[0], &inputs); err != nil {
		return public.MaintenancePayload{}, err
	}
	if err = validateM0NativeInputs(state, inputs); err != nil {
		return public.MaintenancePayload{}, err
	}
	_, err = c.ExecContext(ctx, "INSERT INTO escalation_owner_receipts(migration_id,step_id,epoch,kind,target_id,command_digest,original) VALUES(?,?,?,?,?,?,?)", state.Plan.ID, "maintenance:m0-evidence:"+command.CommandID, state.Epoch, "inventory", state.Plan.ID, command.Digest, command.Payload.Data)
	return command.Payload, err
}
func witnessM0Transport(ctx context.Context, owner *sqliteguard.Owner, state sqliteguard.State, p public.MaintenanceRequest, parent public.MaintenanceExport) (public.MaintenanceExport, error) {
	source, err := m0Source(state, "adhoc:"+p.Session.Target.StoreID)
	if err != nil {
		return public.MaintenanceExport{}, err
	}
	operation := "m0ws:" + m0Hash([]string{p.Session.SessionID, p.Session.Plan.PlanID, p.Session.Plan.ManifestDigest, source.SourceID})
	query := source.SnapshotRequest
	reference := public.MaintenanceRequest{Version: 1, Session: p.Session, OperationID: operation, Payload: query, MaxBytes: 16384}
	// State recovers the original operation before the read selector is added.
	// State's required vectors and positive Limit are specified by
	// maintenance_session_codec.go:35-38,301-304. Project only State fields;
	// Inventory's SnapshotID and pagination cursor are not recovery selectors.
	stateRequest := public.MaintenanceRequest{
		Version: p.Version, Session: p.Session, OperationID: operation,
		Sources: []public.MaintenanceSource{}, Targets: []public.MaintenanceTarget{},
		Limit:   p.Limit,
		Payload: public.MaintenancePayload{Format: "maintenance-state-v1", Data: []byte{}, Digest: public.MaintenanceBytesDigest(nil)},
	}
	origin, err := owner.ReadSession(ctx, stateRequest)
	if err != nil {
		return public.MaintenanceExport{}, m0WitnessRefusal(p, "witnessM0Transport.ReadSession", err)
	}
	if len(origin.Artifacts) != 1 {
		return public.MaintenanceExport{}, m0WitnessRefusal(p, "witnessM0Transport.snapshot", errors.New("retained witness snapshot unavailable"))
	}
	reference.ArtifactID = origin.Artifacts[0].ArtifactID
	records := maintenance.SourceRows{Version: 1, SourceID: source.SourceID, SchemaDigest: source.SchemaDigest, RecordFormats: []string{}, RecordIDs: []string{}, Ordinals: []uint64{}, Records: [][]byte{}}
	responses := []public.MaintenanceResult{}
	chunks := []public.MaintenanceArtifact{}
	for offset := uint64(0); offset < origin.Artifacts[0].SizeBytes; {
		reference.Offset = offset
		r, e := owner.ReadRetainedArtifact(ctx, reference)
		if e != nil {
			return public.MaintenanceExport{}, e
		}
		encoded, e := public.EncodeMaintenanceResult(public.MethodMaintenanceSnapshot, r)
		if e != nil {
			return public.MaintenanceExport{}, e
		}
		responses = append(responses, r)
		chunks = append(chunks, r.Artifacts[0])
		records.RecordFormats = append(records.RecordFormats, public.MethodMaintenanceSnapshot)
		records.RecordIDs = append(records.RecordIDs, reference.ArtifactID+":"+strconv.FormatUint(offset, 10))
		records.Ordinals = append(records.Ordinals, uint64(len(records.Records)))
		records.Records = append(records.Records, encoded)
		if len(records.Records) > 64 || len(r.Artifacts[0].Data) == 0 {
			return public.MaintenanceExport{}, sqliteguard.ErrConflict
		}
		offset += uint64(len(r.Artifacts[0].Data))
	}
	if err = (sqliteguard.SnapshotArtifact{Digest: origin.Artifacts[0].ContentDigest}).VerifyChunks(origin.Artifacts[0], chunks); err != nil {
		return public.MaintenanceExport{}, err
	}
	original := public.MaintenancePayload{Format: maintenance.SourceRowsFormat, Digest: origin.Artifacts[0].ContentDigest, Data: []byte{}}
	for _, chunk := range chunks {
		original.Data = append(original.Data, chunk.Data...)
	}
	payload, err := maintenance.EncodeSourceRows(records)
	if err != nil {
		return public.MaintenanceExport{}, err
	}
	head := origin.Checkpoints[0]
	for _, candidate := range origin.Checkpoints {
		if candidate.SourceID == source.SourceID {
			head = candidate
		}
	}
	exported := m0Export(p, source, head, p.SnapshotID, "snapshot", payload)
	exported.ArtifactID = reference.ArtifactID
	exported.ArtifactDigest = original.Digest
	exported.DatasetDigest = m0Hash([]any{parent, source.SourceID, exported.ArtifactID, original.Digest, uint64(len(original.Data)), head})
	err = validateM0WitnessBindings(state, exported, parent, responses, original)
	return exported, err
}
func validateM0WitnessBindings(state sqliteguard.State, input public.MaintenanceExport, parent public.MaintenanceExport, responses []public.MaintenanceResult, original public.MaintenancePayload) error {
	source, err := m0Source(state, input.SourceID)
	if err != nil {
		return err
	}
	_, content, size, err := DecodeM0WitnessReference(source.Payload)
	if err != nil {
		return err
	}
	rows, err := maintenance.DecodeSourceRows(original)
	if err != nil {
		return err
	}
	if len(responses) == 0 || original.Digest != content || uint64(len(original.Data)) != size || rows.SourceID != source.SourceID || rows.SchemaDigest != source.SchemaDigest || m0Dataset(rows) != source.ExportDigest || input.ArtifactDigest != content || parent.Issuer != state.Plan.Maintenance.Session.Target || !strings.HasPrefix(parent.SourceID, "history:") {
		return sqliteguard.ErrConflict
	}
	if input.DatasetDigest != m0Hash([]any{parent, source.SourceID, input.ArtifactID, content, size, input.Checkpoint}) {
		return sqliteguard.ErrConflict
	}
	expectedOperation := "m0ws:" + m0Hash([]string{state.Plan.Maintenance.Session.SessionID, state.Plan.ID, input.ManifestDigest, source.SourceID})
	for _, r := range responses {
		if len(r.Receipts) != 1 || r.Receipts[0].OperationID != expectedOperation || r.Payload.Digest != source.SnapshotRequest.Digest {
			return errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "witness_binding", Slot: -1})
		}
		matched := false
		for _, head := range r.Checkpoints {
			if head.SourceID == source.SourceID && m0Hash(head) == m0Hash(input.Checkpoint) {
				matched = true
			}
		}
		if !matched {
			return sqliteguard.ErrConflict
		}
		expected := state.Plan.Maintenance.Session
		expected.Epoch = strconv.FormatInt(state.Epoch, 10)
		if e := maintenance.CheckM0IssuerSession(maintenance.M0EpochSlot{Session: expected}, r.Session); e != nil {
			return errors.Join(sqliteguard.ErrConflict, e)
		}
		if len(r.Artifacts) != 1 || r.Artifacts[0].ContentDigest != content || r.Artifacts[0].SourceID != source.SourceID || r.Artifacts[0].SourceIdentity != source.Identity || r.Artifacts[0].ArtifactID != input.ArtifactID {
			return sqliteguard.ErrConflict
		}
	}
	return nil
}
