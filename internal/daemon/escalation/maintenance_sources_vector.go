package escalation

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/sqliteguard"
)

func m0ImageForExport(image public.MaintenanceExport) string {
	return m0Hash([]any{1, image.Issuer, image.PlanID, image.ManifestDigest, image.SourceIdentity, image.ArtifactID, image.ArtifactDigest})
}
func m0OwnSource(state sqliteguard.State, id string) (public.MaintenanceSource, error) {
	source, err := m0Source(state, id)
	if err != nil {
		return source, err
	}
	if state.Plan.Maintenance == nil || source.OwnerID != "native-history" || source.Identity != state.Plan.Maintenance.Session.Target.StoreID || (public.MaintenanceTarget{OwnerID: source.OwnerID, StoreID: source.StoreID, Root: source.Root}) != state.Plan.Maintenance.Session.Target {
		return public.MaintenanceSource{}, errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "local_source", Slot: -1})
	}
	return source, nil
}
func m0WitnessBasis(state sqliteguard.State, slot maintenance.M0EpochSlot) (sqliteguard.State, error) {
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
func checkM0ProofImage(ctx context.Context, c *sql.Conn, owner *sqliteguard.Owner, current sqliteguard.State) error {
	image, err := owner.StateOn(sqliteguard.OwnerReadContext(ctx), c)
	if err != nil {
		return err
	}
	if image.Epoch != current.Epoch || image.Plan.Maintenance == nil || current.Plan.Maintenance == nil || image.Plan.Maintenance.Session != current.Plan.Maintenance.Session {
		return errors.Join(sqliteguard.ErrConflict, &maintenance.M0VectorError{Reason: "image_epoch", Slot: -1})
	}
	return nil
}

// Check frozen observations with the current coverage revision, independently of
// checkpoint sequence. This never rewrites a retained manifest or fingerprint.
func checkM0SourceRevision(plan sqliteguard.Plan) error {
	if plan.Maintenance == nil {
		return nil
	}
	target := plan.Maintenance.Session.Target
	for _, source := range plan.Maintenance.Sources {
		if source.OwnerID != "native-history" || source.StoreID != target.StoreID || source.Root != target.Root {
			continue
		}
		observation := source.LogicalDigest
		if strings.HasPrefix(source.SourceID, "adhoc:") {
			observation = m0Hash([]string{source.LogicalDigest, source.Payload.Digest})
		}
		expected, err := m0NativePrecondition(source.Identity, plan.ProviderNamespace, plan.RepoRoot, observation)
		if err != nil {
			return err
		}
		if source.PreconditionDigest != expected {
			return errors.Join(&sqliteguard.MaintenanceError{Reason: "source_drift", SessionID: plan.Maintenance.Session.SessionID}, &maintenance.M0VectorError{Reason: "profile_revision", Slot: -1})
		}
	}
	return nil
}

func decodeM0WitnessBundle(payload public.MaintenancePayload) ([]public.MaintenanceResult, public.MaintenancePayload, error) {
	rows, err := maintenance.DecodeSourceRows(payload)
	if err != nil {
		return nil, public.MaintenancePayload{}, err
	}
	responses := []public.MaintenanceResult{}
	chunks := []public.MaintenanceArtifact{}
	original := public.MaintenancePayload{Format: maintenance.SourceRowsFormat, Data: []byte{}}
	for i, raw := range rows.Records {
		if rows.RecordFormats[i] != public.MethodMaintenanceSnapshot {
			return nil, original, sqliteguard.ErrConflict
		}
		r, e := public.DecodeMaintenanceResult(public.MethodMaintenanceSnapshot, raw)
		if e != nil || len(r.Artifacts) != 1 || len(r.Receipts) != 1 {
			return nil, original, sqliteguard.ErrConflict
		}
		chunk := r.Artifacts[0]
		request := public.MaintenanceRequest{Version: 1, Session: r.Session, OperationID: r.Receipts[0].OperationID, Payload: r.Payload, ArtifactID: chunk.ArtifactID, Offset: chunk.Offset, MaxBytes: 16384}
		if _, e = public.DecodeMaintenanceResponse(public.MethodMaintenanceSnapshot, request, raw); e != nil {
			return nil, original, e
		}
		command, e := public.MaintenanceRequestDigest(public.MethodMaintenanceSnapshot, request)
		if e != nil {
			return nil, original, e
		}
		result, e := public.MaintenanceResultDigest(public.MethodMaintenanceSnapshot, r)
		if e != nil || r.Receipts[0].CommandDigest != command || r.Receipts[0].ResultDigest != result {
			return nil, original, sqliteguard.ErrConflict
		}
		if chunk.SizeBytes > 1<<20 {
			return nil, original, sqliteguard.ErrConflict
		}
		responses = append(responses, r)
		chunks = append(chunks, chunk)
		original.Data = append(original.Data, chunk.Data...)
	}
	if len(chunks) == 0 {
		return nil, original, sqliteguard.ErrConflict
	}
	original.Digest = chunks[0].ContentDigest
	if err = (sqliteguard.SnapshotArtifact{Digest: original.Digest}).VerifyChunks(chunks[0], chunks); err != nil {
		return nil, original, err
	}
	return responses, original, nil
}

func loadM0NativeImage(ctx context.Context, c *sql.Conn, state sqliteguard.State, view string) (sqliteguard.SnapshotArtifact, public.MaintenanceResult, error) {
	operations, err := m0SnapshotOperations(ctx, c, state)
	if err != nil {
		return sqliteguard.SnapshotArtifact{}, public.MaintenanceResult{}, err
	}
	for _, operation := range operations {
		a, r, e := loadM0WitnessArtifact(ctx, c, state, operation)
		if e != nil {
			return a, r, e
		}
		if len(r.Artifacts) != 1 || r.Artifacts[0].Format != "sqlite-image-v1" {
			continue
		}
		image := m0Image(r.Session, r.Artifacts[0])
		for _, source := range state.Plan.Maintenance.Sources {
			if _, err := m0OwnSource(state, source.SourceID); err != nil {
				continue
			}
			for _, tag := range []string{"image", "data", "session-proof", "witness-transport"} {
				if view == m0View(source.SourceID, tag, image) {
					return a, r, nil
				}
			}
		}
	}
	return sqliteguard.SnapshotArtifact{}, public.MaintenanceResult{}, sqliteguard.ErrConflict
}
