package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strconv"
	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/sqliteguard"
)

func providerM0Rows(ctx context.Context, c *sql.Conn, plan localMaintenancePlan, snapshot string) ([]public.MaintenancePayload, error) {
	var encoded []byte
	if err := c.QueryRowContext(ctx, "SELECT plan FROM decision_migration_control WHERE singleton=1").Scan(&encoded); err != nil {
		return nil, err
	}
	var frozen sqliteguard.Plan
	if err := jsonstrict.Decode(encoded, &frozen); err != nil {
		return nil, err
	}
	if frozen.Maintenance == nil {
		return nil, sqliteguard.ErrConflict
	}
	source, err := providerM0OwnSource(sqliteguard.State{Plan: frozen})
	if err != nil {
		return nil, err
	}
	identity := source.Identity
	records, err := providerM0Records(ctx, c, identity)
	if err != nil {
		return nil, err
	}
	pages := []public.MaintenancePayload{}
	for first := 0; first < len(records) || first == 0; first += 64 {
		end := min(first+64, len(records))
		batch := localMaintenanceBatch{Version: 1, SourceIdentity: identity, SnapshotID: snapshot, BatchID: "m0b:" + providerM0Hash([]any{snapshot, first, records}), Ordinal: uint64(first), Records: records[first:end], SourceDigest: providerM0Hash(records)}
		payload, err := providerM0Result("source-batch-v1", batch)
		if err != nil {
			return nil, err
		}
		if err = plan.ValidateM0Payload(payload); err != nil {
			return nil, err
		}
		pages = append(pages, payload)
		if end == len(records) {
			break
		}
	}
	return pages, nil
}

func providerM0ProofRows(ctx context.Context, c *sql.Conn, state sqliteguard.State) ([]public.MaintenancePayload, error) {
	operations, err := providerM0Operations(ctx, c, state)
	if err != nil {
		return nil, err
	}
	source, err := providerM0OwnSource(state)
	if err != nil {
		return nil, err
	}
	rows := maintenance.SourceRows{Version: 1, SourceID: source.SourceID, SchemaDigest: source.SchemaDigest, RecordFormats: []string{}, RecordIDs: []string{}, Ordinals: []uint64{}, Records: [][]byte{}}
	for _, step := range operations {
		op, r, e := providerM0LoadOperation(ctx, c, state, step)
		if e != nil {
			return nil, e
		}
		if op.Method != public.MethodMaintenanceSessionBegin && op.Method != public.MethodMaintenanceSessionResume {
			continue
		}
		if op.Method == public.MethodMaintenanceSessionResume && r.Session.Epoch != strconv.FormatInt(state.Epoch, 10) {
			continue
		}
		rows.RecordFormats = append(rows.RecordFormats, op.Method)
		rows.RecordIDs = append(rows.RecordIDs, op.Method+":"+public.MaintenanceBytesDigest(op.Result))
		rows.Ordinals = append(rows.Ordinals, uint64(len(rows.Records)))
		rows.Records = append(rows.Records, bytes.Clone(op.Result))
	}
	if len(rows.Records) == 0 {
		return nil, sqliteguard.ErrConflict
	}
	return providerM0NeutralPages(rows)
}

func providerM0OwnSource(state sqliteguard.State) (public.MaintenanceSource, error) {
	var found public.MaintenanceSource
	if state.Plan.Maintenance == nil {
		return found, sqliteguard.ErrConflict
	}
	target := state.Plan.Maintenance.Session.Target
	for _, source := range state.Plan.Maintenance.Sources {
		if source.OwnerID == "provider" && (public.MaintenanceTarget{OwnerID: source.OwnerID, StoreID: source.StoreID, Root: source.Root}) == target {
			if found.SourceID != "" {
				return found, errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "owner_duplicate", Slot: -1})
			}
			found = source
		}
	}
	if found.SourceID == "" || target.OwnerID != "provider" || target.StoreID != state.Plan.ProviderNamespace || target.Root != state.Plan.RepoRoot {
		return found, errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "local_source", Slot: -1})
	}
	return found, nil
}
func providerM0WitnessBasis(state sqliteguard.State, slot maintenance.M0EpochSlot) (sqliteguard.State, error) {
	epoch, err := strconv.ParseInt(slot.Session.Epoch, 10, 64)
	if err != nil || epoch <= 0 || state.Plan.Maintenance == nil {
		return state, errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "epoch_mismatch", Slot: -1})
	}
	basis := state
	plan := state.Plan
	request := *state.Plan.Maintenance
	request.Session = slot.Session
	plan.Maintenance = &request
	basis.Plan = plan
	basis.Epoch = epoch
	return basis, nil
}
func providerM0EvidenceBatch(payload public.MaintenancePayload, source public.MaintenanceSource) (localMaintenanceBatch, error) {
	var result localMaintenanceResult
	var batch localMaintenanceBatch
	raw, err := localMaintenancePayloadBytes(payload, "local-maintenance-result-v1")
	if err != nil {
		return batch, err
	}
	if err = decodeLocalMaintenanceObject(raw, &result); err != nil {
		return batch, err
	}
	if result.Version != 1 || result.ResultFormat != "source-batch-v1" || result.ResultDigest != public.MaintenanceBytesDigest(result.OriginalResult) || !localBinaryCanonical(raw, "original_result", result.OriginalResult) {
		return batch, errMaintenancePayload
	}
	if err = decodeM0BatchForSource(result.OriginalResult, source.Identity); err != nil {
		return batch, err
	}
	err = decodeLocalMaintenanceObject(result.OriginalResult, &batch)
	return batch, err
}
func checkM0ProviderProofImage(ctx context.Context, c *sql.Conn, owner *sqliteguard.Owner, current sqliteguard.State) error {
	image, err := owner.StateOn(sqliteguard.OwnerReadContext(ctx), c)
	if err != nil {
		return err
	}
	if image.Epoch != current.Epoch || image.Plan.Maintenance == nil || current.Plan.Maintenance == nil || image.Plan.Maintenance.Session != current.Plan.Maintenance.Session {
		return errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "image_epoch", Slot: -1})
	}
	return nil
}

func checkM0ProviderRevision(plan sqliteguard.Plan) error {
	if plan.Maintenance == nil {
		return nil
	}
	source, err := providerM0OwnSource(sqliteguard.State{Plan: plan})
	if err != nil {
		return err
	}
	expected, err := m0ProviderPrecondition(source.Identity, plan.ProviderNamespace, plan.RepoRoot, source.LogicalDigest)
	if err != nil {
		return err
	}
	if source.PreconditionDigest != expected {
		return errors.Join(&sqliteguard.MaintenanceError{Reason: "source_drift", SessionID: plan.Maintenance.Session.SessionID}, &maintenance.M0VectorError{Reason: "profile_revision", Slot: -1})
	}
	return nil
}
