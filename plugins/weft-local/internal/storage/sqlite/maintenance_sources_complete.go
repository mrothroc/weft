package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/sqliteuri"
	"wefthq.dev/weft/internal/sqliteguard"
)

func (s *SQLiteStore) stageM0Provider(ctx context.Context, c *sql.Conn, state sqliteguard.State, p public.MaintenanceRequest, owner *sqliteguard.Owner) error {
	if owner == nil || state.Plan.Maintenance == nil {
		return sqliteguard.ErrConflict
	}
	plan, err := decodeLocalMaintenancePlan(state.Plan.Maintenance.Payload, true)
	if err != nil {
		return err
	}
	return owner.StageExportsOn(ctx, c, state, p, func(inputs []public.MaintenanceExport) error { return validateM0ProviderInputs(plan, state, inputs) })
}

func decodeM0WitnessTransport(input public.MaintenanceExport, readRequests []public.MaintenanceRequest) (public.MaintenancePayload, []public.MaintenanceResult, error) {
	rows, err := maintenance.DecodeSourceRows(input.Payload)
	original := public.MaintenancePayload{Format: maintenance.SourceRowsFormat, Data: []byte{}}
	if err != nil {
		return original, nil, err
	}
	responses := []public.MaintenanceResult{}
	chunks := []public.MaintenanceArtifact{}
	if len(rows.Records) == 0 || len(readRequests) != len(rows.Records) {
		return original, nil, sqliteguard.ErrConflict
	}
	for i, raw := range rows.Records {
		if rows.RecordFormats[i] != public.MethodMaintenanceSnapshot || rows.Ordinals[i] != uint64(i) {
			return original, nil, sqliteguard.ErrConflict
		}
		r, e := public.DecodeMaintenanceResponse(public.MethodMaintenanceSnapshot, readRequests[i], raw)
		if e != nil || len(r.Artifacts) != 1 || len(r.Receipts) != 1 {
			return original, nil, sqliteguard.ErrConflict
		}
		if r.Artifacts[0].SizeBytes > 1<<20 {
			return original, nil, sqliteguard.ErrConflict
		}
		responses = append(responses, r)
		chunks = append(chunks, r.Artifacts[0])
		original.Data = append(original.Data, r.Artifacts[0].Data...)
	}
	original.Digest = chunks[0].ContentDigest
	err = (sqliteguard.SnapshotArtifact{Digest: original.Digest}).VerifyChunks(chunks[0], chunks)
	return original, responses, err
}

func validateM0WitnessBindings(state sqliteguard.State, input public.MaintenanceExport, parent public.MaintenanceExport, responses []public.MaintenanceResult, original public.MaintenancePayload) error {
	source, err := providerM0Source(state, input.SourceID)
	if err != nil {
		return err
	}
	reference, err := maintenance.DecodeSourceRows(source.Payload)
	if err != nil {
		return err
	}
	if !slices.Equal(reference.RecordFormats, []string{"sha256", "sha256", "decimal"}) || !slices.Equal(reference.RecordIDs, []string{"inspection", "content", "size"}) || !slices.Equal(reference.Ordinals, []uint64{0, 1, 2}) {
		return sqliteguard.ErrConflict
	}
	content := string(reference.Records[1])
	size, err := strconv.ParseUint(string(reference.Records[2]), 10, 64)
	if err != nil || strconv.FormatUint(size, 10) != string(reference.Records[2]) || original.Digest != content || uint64(len(original.Data)) != size || input.ArtifactDigest != content || parent.Issuer.OwnerID != "native-history" || !strings.HasPrefix(parent.SourceID, "history:") {
		return sqliteguard.ErrConflict
	}
	rows, err := maintenance.DecodeSourceRows(original)
	if err != nil || rows.SourceID != source.SourceID || rows.SchemaDigest != source.SchemaDigest || providerM0Hash(rows) != source.ExportDigest || input.DatasetDigest != providerM0Hash([]any{parent, source.SourceID, input.ArtifactID, content, size, input.Checkpoint}) || len(responses) == 0 {
		return sqliteguard.ErrConflict
	}
	expectedOperation := "m0ws:" + providerM0Hash([]string{state.Plan.Maintenance.Session.SessionID, state.Plan.ID, input.ManifestDigest, source.SourceID})
	for _, r := range responses {
		expected := state.Plan.Maintenance.Session
		expected.Epoch = strconv.FormatInt(state.Epoch, 10)
		if e := maintenance.CheckM0IssuerSession(maintenance.M0EpochSlot{Session: expected}, r.Session); e != nil {
			return errors.Join(sqliteguard.ErrConflict, e)
		}
		if r.Session.Target != input.Issuer || r.Session.Plan != input.Checkpoint.Plan || len(r.Artifacts) != 1 || len(r.Receipts) != 1 || r.Receipts[0].OperationID != expectedOperation || r.Artifacts[0].ArtifactID != input.ArtifactID || r.Artifacts[0].ContentDigest != content || r.Artifacts[0].SourceID != source.SourceID || r.Artifacts[0].SourceIdentity != source.Identity || r.Payload.Digest != source.SnapshotRequest.Digest {
			return sqliteguard.ErrConflict
		}
		found := false
		for _, head := range r.Checkpoints {
			if reflect.DeepEqual(head, input.Checkpoint) {
				found = true
			}
		}
		if !found {
			return sqliteguard.ErrConflict
		}
	}
	return nil
}

// The receiver decodes neutral host projections and only its own local batches.
// It never opens the native SQLite image or interprets native authority bodies.
func validateM0ProviderInputs(plan localMaintenancePlan, state sqliteguard.State, inputs []public.MaintenanceExport) error {
	if state.Plan.Maintenance == nil || len(inputs) == 0 {
		return sqliteguard.ErrConflict
	}
	type view struct {
		first    public.MaintenanceExport
		pages    []public.MaintenancePayload
		end      uint64
		complete bool
	}
	registry, err := maintenance.BuildM0OwnerRegistry(state.Plan.Maintenance.Sources, state.Plan.Maintenance.Targets)
	if err != nil {
		return errors.Join(sqliteguard.ErrConflict, err)
	}
	groups := map[string]*view{}
	order := []string{}
	images := map[maintenance.M0OwnerKey]public.MaintenanceExport{}
	for _, input := range inputs {
		source, err := providerM0Source(state, input.SourceID)
		if err != nil {
			return err
		}
		if input.Issuer != (public.MaintenanceTarget{OwnerID: source.OwnerID, StoreID: source.StoreID, Root: source.Root}) || input.SourceIdentity != source.Identity || input.PlanID != state.Plan.ID || input.ManifestDigest != state.Plan.Maintenance.Session.Plan.ManifestDigest || input.Checkpoint.SourceID != source.SourceID || input.Checkpoint.SchemaDigest != source.SchemaDigest || input.Payload.Digest != public.MaintenanceBytesDigest(input.Payload.Data) {
			return sqliteguard.ErrConflict
		}
		key := input.SourceID + "\x00" + input.SnapshotID
		g := groups[key]
		if g == nil {
			g = &view{first: input}
			groups[key] = g
			order = append(order, key)
		} else if g.complete || g.first.DatasetDigest != input.DatasetDigest || g.first.TotalRecords != input.TotalRecords || !reflect.DeepEqual(g.first.Checkpoint, input.Checkpoint) {
			return sqliteguard.ErrConflict
		}
		if input.FirstOrdinal != g.end {
			return sqliteguard.ErrConflict
		}
		switch input.Kind {
		case "records":
			if input.RecordCount > input.TotalRecords || g.end > input.TotalRecords-input.RecordCount {
				return sqliteguard.ErrConflict
			}
			g.end += input.RecordCount
		case "snapshot":
			if !input.Complete {
				return sqliteguard.ErrConflict
			}
			if !strings.HasPrefix(input.SourceID, "adhoc:") {
				if images[maintenance.M0OwnerKey{OwnerID: input.Issuer.OwnerID, AttachmentIdentity: input.SourceIdentity}].SourceID != "" || (!strings.HasPrefix(input.SourceID, "history:") && source.OwnerID == "native-history") || input.SnapshotID != providerM0View(input.SourceID, "image", providerM0Image(input)) {
					return sqliteguard.ErrConflict
				}
				images[maintenance.M0OwnerKey{OwnerID: input.Issuer.OwnerID, AttachmentIdentity: input.SourceIdentity}] = input
			}
		default:
			return sqliteguard.ErrConflict
		}
		g.pages = append(g.pages, input.Payload)
		g.complete = input.Complete
	}
	if len(images) != len(registry.Owners()) {
		return errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "owner_missing", Slot: -1})
	}
	for _, owner := range registry.Owners() {
		image := images[owner.Key]
		if image.SourceID != owner.ImageSourceID {
			return errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "owner_missing", Slot: -1})
		}
	}
	required := map[string]bool{}
	for _, source := range state.Plan.Maintenance.Sources {
		image, ok := images[maintenance.M0OwnerKey{OwnerID: source.OwnerID, AttachmentIdentity: source.Identity}]
		if !ok || image.Issuer != (public.MaintenanceTarget{OwnerID: source.OwnerID, StoreID: source.StoreID, Root: source.Root}) {
			return sqliteguard.ErrConflict
		}
		tag := "data"
		if strings.HasPrefix(source.SourceID, "adhoc:") {
			tag = "witness-transport"
		}
		required[source.SourceID+"\x00"+providerM0View(source.SourceID, tag, providerM0Image(image))] = false
		if strings.HasPrefix(source.SourceID, "history:") || source.OwnerID == "provider" {
			required[source.SourceID+"\x00"+providerM0View(source.SourceID, "session-proof", providerM0Image(image))] = false
		}
	}
	proofs := []maintenance.M0ProofView{}
	for _, key := range order {
		g := groups[key]
		input := g.first
		if _, ok := required[key]; !ok {
			continue
		}
		image := images[maintenance.M0OwnerKey{OwnerID: input.Issuer.OwnerID, AttachmentIdentity: input.SourceIdentity}]
		if input.Kind == "records" && input.SnapshotID == providerM0View(input.SourceID, "session-proof", providerM0Image(image)) {
			rows, e := providerM0NeutralRows(g.pages)
			if e != nil {
				return e
			}
			proofs = append(proofs, maintenance.M0ProofView{Image: image, Export: input, Rows: rows})
		}
	}
	slots, e := maintenance.DecodeM0EpochVector(registry, state.Plan.Maintenance.Session, proofs)
	if e != nil {
		return errors.Join(sqliteguard.ErrConflict, e)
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
	for _, key := range order {
		g := groups[key]
		input := g.first
		if !g.complete || input.Kind == "records" && g.end != input.TotalRecords {
			return sqliteguard.ErrConflict
		}
		if _, ok := required[key]; !ok {
			if input.Kind == "snapshot" && !strings.HasPrefix(input.SourceID, "adhoc:") {
				continue
			}
			return sqliteguard.ErrConflict
		}
		required[key] = true
		image := images[maintenance.M0OwnerKey{OwnerID: input.Issuer.OwnerID, AttachmentIdentity: input.SourceIdentity}]
		imageID := providerM0Image(image)
		if strings.HasPrefix(input.SourceID, "adhoc:") {
			if input.Kind != "snapshot" || len(g.pages) != 1 {
				return sqliteguard.ErrConflict
			}
			requests := []public.MaintenanceRequest{}
			bundle, err := maintenance.DecodeSourceRows(input.Payload)
			if err != nil {
				return err
			}
			source, _ := providerM0Source(state, input.SourceID)
			for _, raw := range bundle.Records {
				r, e := public.DecodeMaintenanceResult(public.MethodMaintenanceSnapshot, raw)
				if e != nil || len(r.Artifacts) != 1 || len(r.Receipts) != 1 {
					return sqliteguard.ErrConflict
				}
				requests = append(requests, public.MaintenanceRequest{Version: 1, Session: r.Session, OperationID: r.Receipts[0].OperationID, Payload: source.SnapshotRequest, ArtifactID: r.Artifacts[0].ArtifactID, Offset: r.Artifacts[0].Offset, MaxBytes: 16384})
			}
			original, responses, err := decodeM0WitnessTransport(input, requests)
			if err != nil {
				return err
			}
			key := maintenance.M0OwnerKey{OwnerID: input.Issuer.OwnerID, AttachmentIdentity: input.SourceIdentity}
			basis, e := providerM0WitnessBasis(state, byOwner[key])
			if e != nil {
				return e
			}
			if err = validateM0WitnessBindings(basis, input, images[key], responses, original); err != nil {
				return err
			}
			continue
		}
		if input.Kind != "records" {
			return sqliteguard.ErrConflict
		}
		tag := "session-proof"
		if input.SnapshotID == providerM0View(input.SourceID, "data", imageID) {
			tag = "data"
		}
		commitment := ""
		if input.Payload.Format == maintenance.SourceRowsFormat {
			rows, err := providerM0NeutralRows(g.pages)
			if err != nil || rows.SourceID != input.SourceID || uint64(len(rows.Records)) != g.end {
				return sqliteguard.ErrConflict
			}
			commitment = providerM0Hash(rows)
			if tag == "session-proof" {
				for i, raw := range rows.Records {
					method := rows.RecordFormats[i]
					if method != public.MethodMaintenanceSessionBegin && method != public.MethodMaintenanceSessionResume {
						return sqliteguard.ErrConflict
					}
					r, e := public.DecodeMaintenanceResult(method, raw)
					if e != nil || r.Session.Target != input.Issuer || r.Session.Plan != input.Checkpoint.Plan || r.Session.SessionID != state.Plan.Maintenance.Session.SessionID {
						return sqliteguard.ErrConflict
					}
				}
				if len(rows.Records) == 0 {
					return sqliteguard.ErrConflict
				}
			}
		} else {
			if input.Issuer.OwnerID != "provider" || tag != "data" {
				return sqliteguard.ErrConflict
			}
			records := []localMaintenanceRecord{}
			for _, payload := range g.pages {
				source, _ := providerM0Source(state, input.SourceID)
				if _, err := providerM0EvidenceBatch(payload, source); err != nil {
					return err
				}
				var result localMaintenanceResult
				var batch localMaintenanceBatch
				if err := decodeLocalMaintenanceObject(payload.Data, &result); err != nil {
					return err
				}
				if err := decodeLocalMaintenanceObject(result.OriginalResult, &batch); err != nil {
					return err
				}
				if result.ResultFormat != "source-batch-v1" || batch.SourceIdentity != input.SourceIdentity || batch.SnapshotID != input.SnapshotID || batch.Ordinal != uint64(len(records)) || batch.SourceDigest != input.Checkpoint.ExportDigest {
					return sqliteguard.ErrConflict
				}
				records = append(records, batch.Records...)
			}
			if uint64(len(records)) != g.end {
				return sqliteguard.ErrConflict
			}
			commitment = providerM0Hash(records)
		}
		if tag == "data" && commitment != input.Checkpoint.ExportDigest {
			return sqliteguard.ErrConflict
		}
		if input.DatasetDigest != providerM0Hash([]any{1, input.SourceID, tag, imageID, commitment}) {
			return sqliteguard.ErrConflict
		}
	}
	for _, seen := range required {
		if !seen {
			return sqliteguard.ErrConflict
		}
	}
	return nil
}

func prepareM0ProviderCommand(plan localMaintenancePlan, state sqliteguard.State, p public.MaintenanceRequest, heads []public.MaintenanceCheckpoint) (public.MaintenanceCommand, error) {
	if err := validateM0ProviderInputs(plan, state, p.Inputs); err != nil {
		return public.MaintenanceCommand{}, err
	}
	evidence := localMaintenanceEvidence{Version: 1, ManifestDigest: p.Session.Plan.ManifestDigest, SourceDigest: providerM0Hash(p.Inputs), DestinationDigest: providerM0Hash(heads), Counts: map[string]uint64{"history": 0, "intents": 0, "reconciled": 0, "unresolved": 0}}
	for _, input := range p.Inputs {
		if input.Kind == "records" {
			if strings.HasPrefix(input.SourceID, "history:") {
				evidence.Counts["history"] += input.RecordCount
			}
			if input.Issuer.OwnerID == "provider" && input.Payload.Format != "core-owned-rows-v1" {
				evidence.Counts["intents"] += input.RecordCount
			}
		}
	}
	raw, err := json.Marshal(evidence)
	if err != nil {
		return public.MaintenanceCommand{}, err
	}
	own, err := providerM0OwnSource(state)
	if err != nil {
		return public.MaintenanceCommand{}, err
	}
	step := localMaintenanceStep{Version: 1, Step: "checkpoint", CommandFormat: "evidence-v1", CommandBytes: raw, CommandDigest: public.MaintenanceBytesDigest(raw), SourceIdentity: own.Identity, SourceDigest: evidence.SourceDigest}
	encoded, err := json.Marshal(step)
	if err != nil {
		return public.MaintenanceCommand{}, err
	}
	payload := public.MaintenancePayload{Format: "local-maintenance-step-v1", Data: encoded, Digest: public.MaintenanceBytesDigest(encoded)}
	if err = plan.ValidateM0Payload(payload); err != nil {
		return public.MaintenanceCommand{}, err
	}
	command := public.MaintenanceCommand{Target: p.Session.Target, Plan: p.Session.Plan, SessionID: p.Session.SessionID, PrincipalID: p.Session.PrincipalID, CommandID: "m0c:" + providerM0Hash([]string{p.OperationID, payload.Digest}), OperationID: "m0a:" + public.MaintenanceBytesDigest([]byte(p.OperationID)), InputExportIDs: []string{}, InputDigest: providerM0Hash(p.Inputs), ExpectedCheckpoints: heads, Payload: payload}
	for _, input := range p.Inputs {
		command.InputExportIDs = append(command.InputExportIDs, input.SourceID+":"+input.SnapshotID)
	}
	command.Digest, err = public.MaintenancePreparedCommandDigest(command)
	return command, err
}

func applyM0ProviderEvidence(ctx context.Context, c *sql.Conn, state sqliteguard.State, command public.MaintenanceCommand) (public.MaintenancePayload, error) {
	plan, err := decodeLocalMaintenancePlan(state.Plan.Maintenance.Payload, true)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	if err = plan.ValidateM0Payload(command.Payload); err != nil {
		return public.MaintenancePayload{}, err
	}
	var step localMaintenanceStep
	if err = decodeLocalMaintenanceObject(command.Payload.Data, &step); err != nil {
		return public.MaintenancePayload{}, err
	}
	_, err = c.ExecContext(ctx, "INSERT INTO decision_migration_receipts(migration_id,step_id,epoch,kind,target_id,command_digest,original) VALUES(?,?,?,?,?,?,?)", state.Plan.ID, "maintenance:m0-evidence:"+command.CommandID, state.Epoch, "inventory", state.Plan.ID, command.Digest, step.CommandBytes)
	if err != nil {
		return public.MaintenancePayload{}, err
	}
	var evidence localMaintenanceEvidence
	if err = decodeLocalMaintenanceObject(step.CommandBytes, &evidence); err != nil {
		return public.MaintenancePayload{}, err
	}
	return providerM0Result("evidence-v1", evidence)
}

func providerM0Read(ctx context.Context, path string, accept func(*sql.Conn) error) (err error) {
	guard, err := lockSQLiteProject(path, false)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, guard.Close()) }()
	db, err := sql.Open("sqlite", sqliteuri.File(path, "mode=ro&_pragma=query_only(1)"))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, c.Close()) }()
	if _, err = c.ExecContext(ctx, "BEGIN"); err != nil {
		return err
	}
	defer func() { _, e := c.ExecContext(context.WithoutCancel(ctx), "ROLLBACK"); err = errors.Join(err, e) }()
	return accept(c)
}

func providerM0CompleteVersion(version int) bool { return version == 2 }
