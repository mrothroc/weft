package sqliteguard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strconv"
	"sync/atomic"

	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

type preparedObservationKey struct{}
type preparedObservationScope struct {
	active         atomic.Bool
	path, identity string
}

// WithPreparedObservation lends a read-only preparation lifetime. This is not a
// session, a clear census, writer exclusion or permission for a business effect.
// The native adapter retains its writer/continuity barriers for a final handoff.
func (o *Owner) WithPreparedObservation(ctx context.Context, plan Plan, p public.MaintenanceRequest, accept func(context.Context) error) (err error) {
	method := public.MethodMaintenanceSessionState
	if accept == nil || !p.Prepare || p.Session.Epoch != "0" || plan.ID != p.Session.Plan.PlanID || p.Payload.Digest != p.Session.Plan.Digest {
		return ErrConflict
	}
	if err = o.PreflightMaintenance(method, p); err != nil {
		return err
	}
	identity, err := FileIdentity(o.config.SourcePath)
	if err != nil {
		return err
	}
	db, err := o.sessionReader(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	if _, err = c.ExecContext(OwnerReadContext(ctx), "BEGIN"); err != nil {
		return errors.Join(err, c.Close())
	}
	state, readErr := o.read(ctx, c)
	if readErr == nil && state.Phase != "legacy" {
		readErr = ErrConflict
	}
	if readErr == nil {
		readErr = o.config.Verify(OwnerReadContext(ctx), c, plan)
	}
	_, rollbackErr := c.ExecContext(OwnerReadContext(context.WithoutCancel(ctx)), "ROLLBACK")
	if err = errors.Join(readErr, rollbackErr, c.Close()); err != nil {
		return err
	}
	after, err := FileIdentity(o.config.SourcePath)
	if err != nil {
		return err
	}
	if after != identity {
		return ErrConflict
	}
	scope := &preparedObservationScope{path: o.config.SourcePath, identity: identity}
	scope.active.Store(true)
	defer scope.active.Store(false)
	return accept(context.WithValue(ctx, preparedObservationKey{}, scope))
}

// PreparedObservationMatches checks a native owner-created lifetime, not a role
// label. Invalid/expired contexts fail before any file lookup. It grants no effect.
func PreparedObservationMatches(ctx context.Context, path string) bool {
	scope, _ := ctx.Value(preparedObservationKey{}).(*preparedObservationScope)
	if scope == nil || !scope.active.Load() || ctx.Err() != nil || path != scope.path || filepath.Clean(path) != path {
		return false
	}
	identity, err := FileIdentity(path)
	return err == nil && identity == scope.identity
}

// SamePreparedObservation rejects mixing otherwise valid preparation lifetimes.
func SamePreparedObservation(ctx, original context.Context, path string) bool {
	a, _ := ctx.Value(preparedObservationKey{}).(*preparedObservationScope)
	b, _ := original.Value(preparedObservationKey{}).(*preparedObservationScope)
	return a != nil && a == b && PreparedObservationMatches(ctx, path)
}

// StageExportsOn is called only by a compiled native owner's Stage callback on
// its borrowed writer. verify is that owner's fixed record/dataset decoder, never
// a transport callback. Raw formats remain opaque to this neutral receipt owner.
func (o *Owner) StageExportsOn(ctx context.Context, c *sql.Conn, state State, p public.MaintenanceRequest, verify func([]public.MaintenanceExport) error) error {
	method := public.MethodMaintenanceProgress
	if c == nil || verify == nil || p.Mode != "prepare" || !identifier(o.config.Receipts) {
		return ErrConflict
	}
	raw, err := public.EncodeMaintenanceParams(method, p)
	if err != nil {
		return err
	}
	if len(raw) > 1<<20 {
		return public.MaintenanceError("INVALID_PARAMS", "maintenance_limit", method, p.OperationID, p.Session.SessionID)
	}
	actual, err := o.read(ctx, c)
	if err != nil {
		return err
	}
	if !reflect.DeepEqual(actual, state) || !sessionMatches(state, p.Session) || p.Session.Epoch != strconv.FormatInt(state.Epoch, 10) {
		return ErrConflict
	}
	if _, err = o.sessionHeads(ctx, c, state); err != nil {
		return err
	}
	if err = validateStagingSources(state.Plan.Maintenance.Sources, p); err != nil {
		return err
	}
	if err = verify(p.Inputs); err != nil {
		return err
	}
	digest := public.MaintenanceBytesDigest(raw)
	step := "maintenance:staging:" + public.MaintenanceBytesDigest([]byte(p.OperationID))
	var previous []byte
	var previousDigest, kind, target string
	var epoch int64
	err = c.QueryRowContext(OwnerReadContext(ctx), "SELECT epoch,kind,target_id,command_digest,original FROM "+o.config.Receipts+" WHERE migration_id=? AND step_id=?", state.Plan.ID, step).Scan(&epoch, &kind, &target, &previousDigest, &previous)
	if err == nil {
		if epoch != state.Epoch || kind != "inventory" || target != state.Plan.ID || previousDigest != digest || !reflect.DeepEqual(previous, []byte(raw)) {
			return ErrConflict
		}
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	_, err = c.ExecContext(OwnerReadContext(ctx), "INSERT INTO "+o.config.Receipts+"(migration_id,step_id,epoch,kind,target_id,command_digest,original) VALUES(?,?,?,?,?,?,?)", state.Plan.ID, step, state.Epoch, "inventory", state.Plan.ID, digest, []byte(raw))
	return err
}
func validateStagingSources(sources []public.MaintenanceSource, p public.MaintenanceRequest) error {
	type pageKey struct{ source, snapshot, dataset string }
	ends := map[pageKey]uint64{}
	complete := map[pageKey]bool{}
	datasets := map[string]string{}
	totals := map[pageKey]uint64{}
	for _, input := range p.Inputs {
		found := false
		for _, source := range sources {
			if source.SourceID == input.SourceID && source.Identity == input.SourceIdentity && source.OwnerID == input.Issuer.OwnerID && source.StoreID == input.Issuer.StoreID && source.Root == input.Issuer.Root {
				found = true
				break
			}
		}
		if !found || input.PlanID != p.Session.Plan.PlanID || input.ManifestDigest != p.Session.Plan.ManifestDigest || input.Payload.Digest != public.MaintenanceBytesDigest(input.Payload.Data) {
			return ErrConflict
		}
		raw, err := json.Marshal(input.Checkpoint)
		if err != nil {
			return err
		}
		var checked public.MaintenanceCheckpoint
		if err = jsonstrict.Decode(raw, &checked); err != nil {
			return err
		}
		if _, err = public.DecodeMaintenanceCheckpoint(raw); err != nil {
			return err
		}
		if checked.SourceID != input.SourceID || checked.SourceIdentity != input.SourceIdentity || checked.Plan.ManifestDigest != p.Session.Plan.ManifestDigest {
			return ErrConflict
		}
		scope := input.SourceID + "\x00" + input.SnapshotID
		if prior, ok := datasets[scope]; ok && prior != input.DatasetDigest {
			return ErrConflict
		}
		datasets[scope] = input.DatasetDigest
		key := pageKey{input.SourceID, input.SnapshotID, input.DatasetDigest}
		if total, seen := totals[key]; seen && total != input.TotalRecords {
			return ErrConflict
		}
		totals[key] = input.TotalRecords
		if complete[key] || input.FirstOrdinal != ends[key] {
			return ErrConflict
		}
		switch input.Kind {
		case "records":
			ends[key] = input.FirstOrdinal + input.RecordCount
			complete[key] = input.Complete
		case "snapshot":
			complete[key] = true
		default:
			return ErrConflict
		}
	}
	return nil
}
