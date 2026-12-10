package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strconv"

	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
)

type maintenanceCheckpointRecord struct {
	Version    int                          `json:"version"`
	Checkpoint public.MaintenanceCheckpoint `json:"checkpoint"`
}
type checkpointEntry struct {
	head  public.MaintenanceCheckpoint
	epoch int64
}

func (o *Owner) metadataHeads(ctx context.Context, q ownerQuery, s State) ([]public.MaintenanceCheckpoint, error) {
	if s.Plan.Maintenance == nil || o.config.Receipts == "" {
		return nil, ErrConflict
	}
	origin, e := o.operation(ctx, q, s, public.MethodMaintenanceSessionBegin, *s.Plan.Maintenance)
	if e != nil {
		return nil, e
	}
	if len(origin.Result.Receipts) != 1 || len(origin.Result.Receipts[0].BeforeCheckpoints) != 0 || !reflect.DeepEqual(origin.Result.Checkpoints, origin.Result.Receipts[0].AfterCheckpoints) {
		return nil, ErrConflict
	}
	initial, e := registeredScopeSources(s.Plan.Maintenance.Sources, checkpointSourceIDs(origin.Result.Checkpoints))
	if e != nil {
		return nil, e
	}
	rows, e := q.QueryContext(OwnerReadContext(ctx), `SELECT step_id,epoch,kind,target_id,command_digest,original FROM `+o.config.Receipts+` WHERE migration_id=? AND substr(step_id,1,23)='maintenance:checkpoint:'`, s.Plan.ID)
	if e != nil {
		return nil, e
	}
	grouped := map[string]map[uint64]checkpointEntry{}
	for rows.Next() {
		var key, kind, target, digest string
		var epoch int64
		var raw []byte
		if e = rows.Scan(&key, &epoch, &kind, &target, &digest, &raw); e != nil {
			break
		}
		var record maintenanceCheckpointRecord
		if e = jsonstrict.Decode(raw, &record); e != nil {
			break
		}
		object, err := jsonstrict.Object(raw, []string{"checkpoint"})
		if err != nil {
			e = err
			break
		}
		h, err := public.DecodeMaintenanceCheckpoint(object["checkpoint"])
		if err != nil {
			e = err
			break
		}
		actual, err := public.MaintenanceCheckpointDigest(h)
		if err != nil {
			e = err
			break
		}
		if record.Version != 1 || h.Digest != actual || digest != actual || kind != "inventory" || target != h.SourceID || key != maintenanceHead(h.SourceID, h.Sequence) || epoch < 1 || epoch > s.Epoch || h.Target != s.Plan.Maintenance.Session.Target || h.Plan != s.Plan.Maintenance.Session.Plan {
			e = ErrConflict
			break
		}
		if grouped[h.SourceID] == nil {
			grouped[h.SourceID] = map[uint64]checkpointEntry{}
		}
		if _, exists := grouped[h.SourceID][h.Sequence]; exists {
			e = ErrConflict
			break
		}
		grouped[h.SourceID][h.Sequence] = checkpointEntry{h, epoch}
	}
	if e = errors.Join(e, rows.Err(), rows.Close()); e != nil {
		return nil, e
	}
	if len(grouped) != len(initial) {
		return nil, ErrConflict
	}
	out := []public.MaintenanceCheckpoint{}
	for _, source := range initial {
		entries := grouped[source.SourceID]
		if len(entries) == 0 {
			return nil, ErrConflict
		}
		var previous checkpointEntry
		for n := uint64(0); n < uint64(len(entries)); n++ {
			entry, exists := entries[n]
			if !exists {
				return nil, ErrConflict
			}
			h := entry.head
			if h.SourceIdentity != source.Identity || h.SchemaDigest != source.SchemaDigest || h.Sequence != n {
				return nil, ErrConflict
			}
			if n == 0 {
				if h.ParentDigest != "" || h.SourceDigest != source.LogicalDigest || h.ExportDigest != source.ExportDigest || h.CauseReceiptID != origin.Result.Receipts[0].ReceiptID || entry.epoch != 1 || !containsCheckpoint(origin.Result.Checkpoints, h) {
					return nil, ErrConflict
				}
			} else {
				if h.ParentDigest != previous.head.Digest || entry.epoch < previous.epoch {
					return nil, ErrConflict
				}
				cause, e := o.operationByReceipt(ctx, q, s, h.CauseReceiptID)
				if e != nil {
					return nil, e
				}
				r := cause.Result.Receipts[0]
				if cause.Method != public.MethodMaintenanceProgress || r.Epoch != strconv.FormatInt(entry.epoch, 10) || !containsCheckpoint(r.BeforeCheckpoints, previous.head) || !containsCheckpoint(r.AfterCheckpoints, h) || !reflect.DeepEqual(cause.Result.Checkpoints, r.AfterCheckpoints) {
					return nil, ErrConflict
				}
			}
			previous = entry
		}
		out = append(out, previous.head)
	}
	return out, nil
}
func containsCheckpoint(heads []public.MaintenanceCheckpoint, h public.MaintenanceCheckpoint) bool {
	for _, candidate := range heads {
		if reflect.DeepEqual(candidate, h) {
			return true
		}
	}
	return false
}
func (o *Owner) operationByReceipt(ctx context.Context, q ownerQuery, s State, id string) (maintenanceOperation, error) {
	return o.findOperation(ctx, q, s, `$.result.receipts[0].receipt_id`, id)
}
func (o *Owner) findOperation(ctx context.Context, q ownerQuery, s State, path, value string) (maintenanceOperation, error) {
	// Paths originate in these owner helpers, never in a request.
	rows, e := q.QueryContext(OwnerReadContext(ctx), `SELECT step_id FROM `+o.config.Receipts+` WHERE migration_id=? AND substr(step_id,1,22)='maintenance:operation:' AND json_extract(original,?)=?`, s.Plan.ID, path, value)
	if e != nil {
		return maintenanceOperation{}, e
	}
	keys := []string{}
	for rows.Next() {
		var key string
		if e = rows.Scan(&key); e != nil {
			break
		}
		keys = append(keys, key)
		if len(keys) > 1 {
			break
		}
	}
	if e = errors.Join(e, rows.Err(), rows.Close()); e != nil {
		return maintenanceOperation{}, e
	}
	if len(keys) != 1 {
		return maintenanceOperation{}, ErrConflict
	}
	var raw []byte
	if e = q.QueryRowContext(OwnerReadContext(ctx), `SELECT original FROM `+o.config.Receipts+` WHERE migration_id=? AND step_id=?`, s.Plan.ID, keys[0]).Scan(&raw); e != nil {
		return maintenanceOperation{}, e
	}
	var stored maintenanceOperation
	if e = jsonstrict.Decode(raw, &stored); e != nil {
		return stored, e
	}
	request, e := public.DecodeMaintenanceParams(stored.Method, stored.Request)
	if e != nil {
		return stored, e
	}
	if keys[0] != maintenanceStep(request.OperationID) {
		return stored, ErrConflict
	}
	return o.loadOperation(ctx, q, s, request.OperationID)
}
func (o *Owner) sessionHeads(ctx context.Context, c *sql.Conn, s State) ([]public.MaintenanceCheckpoint, error) {
	if o.config.CurrentSources == nil {
		return nil, ErrConflict
	}
	heads, e := o.metadataHeads(ctx, c, s)
	if e != nil {
		return nil, e
	}
	expected, e := registeredScopeSources(s.Plan.Maintenance.Sources, checkpointSourceIDs(heads))
	if e != nil {
		return nil, e
	}
	current, e := o.config.CurrentSources(OwnerReadContext(ctx), c, s.Plan)
	if e != nil {
		return nil, e
	}
	for i := range expected {
		for _, h := range heads {
			if h.SourceID == expected[i].SourceID {
				expected[i].LogicalDigest = h.SourceDigest
				expected[i].ExportDigest = h.ExportDigest
				expected[i].SchemaDigest = h.SchemaDigest
				if h.Sequence > 0 {
					for _, actual := range current {
						if actual.SourceID == h.SourceID {
							expected[i].PreconditionDigest = actual.PreconditionDigest
						}
					}
				}
			}
		}
	}
	if !sameSourceEvidence(expected, current) {
		return nil, &MaintenanceError{Reason: "source_drift", SessionID: s.Plan.Maintenance.Session.SessionID}
	}
	return heads, nil
}
