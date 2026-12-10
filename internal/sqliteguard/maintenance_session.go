package sqliteguard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strconv"
	"time"

	"wefthq.dev/weft/core/jsonstrict"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/core/timefmt"
)

// Transport records share the owner's existing receipt storage. Reserved keys
// cannot be supplied through the older metadata receipt port.
type maintenanceOperation struct {
	Version     int                      `json:"version"`
	Method      string                   `json:"method"`
	Fingerprint string                   `json:"fingerprint"`
	Request     json.RawMessage          `json:"request"`
	Result      public.MaintenanceResult `json:"result"`
}

func maintenanceStep(id string) string {
	return "maintenance:operation:" + public.MaintenanceBytesDigest([]byte(id))
}
func maintenanceHead(source string, sequence uint64) string {
	return "maintenance:checkpoint:" + public.MaintenanceBytesDigest([]byte(source)) + ":" + strconv.FormatUint(sequence, 10)
}

// BeginSession installs the durable reference and its original response in the
// same owner transaction. The operator context is checked by the owner adapter;
// a reference never supplies authentication or permission to bypass that adapter.
func (o *Owner) BeginSession(ctx context.Context, plan Plan, request public.MaintenanceRequest) (out *Session, err error) {
	err = o.write(ctx, func(c *sql.Conn) error { out, err = o.beginSessionOn(ctx, c, plan, request); return err })
	return
}
func (o *Owner) beginSessionOn(ctx context.Context, c *sql.Conn, plan Plan, p public.MaintenanceRequest) (*Session, error) {
	method := public.MethodMaintenanceSessionBegin
	if _, e := public.EncodeMaintenanceParams(method, p); e != nil {
		return nil, e
	}
	if plan.ID != p.Session.Plan.PlanID || p.Payload.Digest != p.Session.Plan.Digest || o.config.CurrentSources == nil {
		return nil, ErrConflict
	}
	manifest, e := public.MaintenanceManifestDigest(p.Session.Plan.PlanID, p.Sources, p.Targets)
	if e != nil {
		return nil, e
	}
	if manifest != p.Session.Plan.ManifestDigest {
		return nil, ErrConflict
	}
	// Freeze copies, including owner-produced bytes and the initial source registry.
	raw, e := json.Marshal(p)
	if e != nil {
		return nil, e
	}
	var frozen public.MaintenanceRequest
	if e = jsonstrict.Decode(raw, &frozen); e != nil {
		return nil, e
	}
	plan.Maintenance = &frozen
	before, e := o.read(ctx, c)
	if e != nil {
		return nil, e
	}
	if before.Phase != "legacy" {
		if before.Phase == "active" || before.Phase == "retired" {
			return nil, ErrConflict
		}
		if !reflect.DeepEqual(before.Plan, plan) {
			return nil, ErrConflict
		}
		if o.config.Verify != nil {
			if e = o.config.Verify(OwnerReadContext(ctx), c, plan); e != nil {
				return nil, e
			}
		}
		if _, e = o.sessionHeads(ctx, c, before); e != nil {
			return nil, e
		}
		operation, e := o.operation(ctx, c, before, method, p)
		if e != nil {
			return nil, e
		}
		if operation.Result.Session.Epoch != strconv.FormatInt(before.Epoch, 10) {
			return nil, ErrConflict
		}
		return &Session{o, before.Plan, before.Epoch}, nil
	}
	current, e := o.config.CurrentSources(OwnerReadContext(ctx), c, plan)
	if e != nil {
		return nil, e
	}
	selected, e := registeredScopeSources(p.Sources, sourceIDs(current))
	if e != nil {
		return nil, e
	}
	if len(selected) == 0 || !sameSourceEvidence(selected, current) {
		return nil, ErrConflict
	}
	session, e := o.beginOn(ctx, c, plan)
	if e != nil {
		return nil, e
	}
	state := State{Phase: "maintenance", Epoch: session.epoch, Plan: session.plan}
	result := sessionResult(state, p)
	receiptID := "receipt:" + public.MaintenanceBytesDigest([]byte(p.Session.SessionID+":"+p.OperationID))
	for _, source := range selected {
		head := public.MaintenanceCheckpoint{Target: p.Session.Target, Plan: p.Session.Plan, SourceID: source.SourceID, SourceIdentity: source.Identity, Sequence: 0, SourceDigest: source.LogicalDigest, ExportDigest: source.ExportDigest, SchemaDigest: source.SchemaDigest, CauseReceiptID: receiptID}
		head.Digest, e = public.MaintenanceCheckpointDigest(head)
		if e != nil {
			return nil, e
		}
		result.Checkpoints = append(result.Checkpoints, head)
	}
	if e = o.storeOperation(ctx, c, state, method, p, receiptID, nil, &result); e != nil {
		return nil, e
	}
	for _, head := range result.Checkpoints {
		if e = o.storeHead(ctx, c, state, head); e != nil {
			return nil, e
		}
	}
	return session, nil
}

// ResumeSession rotates only the epoch. Exact lost-response replay is accepted
// only while the epoch issued by that original operation is still current.
func (o *Owner) ResumeSession(ctx context.Context, p public.MaintenanceRequest) (out *Session, err error) {
	method := public.MethodMaintenanceSessionResume
	if _, err = public.EncodeMaintenanceParams(method, p); err != nil {
		return nil, err
	}
	err = o.write(ctx, func(c *sql.Conn) error {
		s, e := o.read(ctx, c)
		if e != nil {
			return e
		}
		if !sessionMatches(s, p.Session) || s.Epoch == math.MaxInt64 {
			return ErrConflict
		}
		if o.config.Verify != nil {
			if e = o.config.Verify(OwnerReadContext(ctx), c, s.Plan); e != nil {
				return e
			}
		}
		heads, e := o.sessionHeads(ctx, c, s)
		if e != nil {
			return e
		}
		old, e := o.operation(ctx, c, s, method, p)
		if e == nil {
			if old.Result.Session.Epoch != strconv.FormatInt(s.Epoch, 10) {
				return ErrConflict
			}
			out = &Session{o, s.Plan, s.Epoch}
			return nil
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if p.Session.Epoch != strconv.FormatInt(s.Epoch, 10) || !reflect.DeepEqual(p.Payload, s.Plan.Maintenance.Payload) {
			return ErrConflict
		}
		result, e := c.ExecContext(OwnerReadContext(ctx), `UPDATE `+o.config.Control+` SET epoch=epoch+1 WHERE singleton=1 AND epoch=? AND migration_id=?`, s.Epoch, s.Plan.ID)
		if e != nil {
			return e
		}
		n, e := result.RowsAffected()
		if e != nil {
			return e
		}
		if n != 1 {
			return ErrConflict
		}
		s.Epoch++
		reply := sessionResult(s, p)
		reply.Checkpoints = heads
		id := "receipt:" + public.MaintenanceBytesDigest([]byte(p.Session.SessionID+":"+p.OperationID))
		if e = o.storeOperation(ctx, c, s, method, p, id, heads, &reply); e != nil {
			return e
		}
		out = &Session{o, s.Plan, s.Epoch}
		return nil
	})
	return
}
func sessionMatches(s State, ref public.MaintenanceSession) bool {
	if s.Plan.Maintenance == nil || s.Phase != "maintenance" && s.Phase != "staging" && s.Phase != "ready" {
		return false
	}
	initial := s.Plan.Maintenance.Session
	return ref.Target == initial.Target && ref.Plan == initial.Plan && ref.SessionID == initial.SessionID && ref.PrincipalID == initial.PrincipalID
}
func sessionResult(s State, p public.MaintenanceRequest) public.MaintenanceResult {
	ref := p.Session
	ref.Epoch = strconv.FormatInt(s.Epoch, 10)
	return public.MaintenanceResult{Version: public.MaintenanceVersion, Session: ref, Phase: s.Phase, Sources: []public.MaintenanceSource{}, Receipts: []public.MaintenanceReceipt{}, Checkpoints: []public.MaintenanceCheckpoint{}, Commands: []public.MaintenanceCommand{}, RequiredSources: []string{}, Artifacts: []public.MaintenanceArtifact{}, Exports: []public.MaintenanceExport{}, Payload: p.Payload}
}
func sourceIDs(sources []public.MaintenanceSource) []string {
	ids := make([]string, 0, len(sources))
	for _, s := range sources {
		ids = append(ids, s.SourceID)
	}
	return ids
}
func checkpointSourceIDs(heads []public.MaintenanceCheckpoint) []string {
	ids := make([]string, 0, len(heads))
	for _, h := range heads {
		ids = append(ids, h.SourceID)
	}
	return ids
}

// The native owner declares its managed scopes; registry bytes never choose
// those scopes. A shared-file session can cover distinct read-only exporters.
func registeredScopeSources(registry []public.MaintenanceSource, ids []string) ([]public.MaintenanceSource, error) {
	selected := map[string]bool{}
	for _, id := range ids {
		if id == "" || selected[id] {
			return nil, ErrConflict
		}
		selected[id] = true
	}
	if len(selected) == 0 {
		return nil, ErrConflict
	}
	out := []public.MaintenanceSource{}
	for _, source := range registry {
		if selected[source.SourceID] {
			out = append(out, source)
		}
	}
	if len(out) != len(selected) {
		return nil, ErrConflict
	}
	return out, nil
}
func sameSourceEvidence(expected, actual []public.MaintenanceSource) bool {
	if len(expected) != len(actual) {
		return false
	}
	seen := map[string]bool{}
	for _, a := range actual {
		found := false
		for _, b := range expected {
			if a.SourceID == b.SourceID && !seen[a.SourceID] && a.Identity == b.Identity && a.OwnerID == b.OwnerID && a.StoreID == b.StoreID && a.Root == b.Root && a.SchemaDigest == b.SchemaDigest && a.LogicalDigest == b.LogicalDigest && a.ExportDigest == b.ExportDigest && a.PreconditionsClear && b.PreconditionsClear && a.PreconditionDigest == b.PreconditionDigest && reflect.DeepEqual(a.Aliases, b.Aliases) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
		seen[a.SourceID] = true
	}
	return true
}
func (o *Owner) storeHead(ctx context.Context, c *sql.Conn, s State, h public.MaintenanceCheckpoint) error {
	raw, e := json.Marshal(maintenanceCheckpointRecord{Version: 1, Checkpoint: h})
	if e != nil {
		return e
	}
	_, e = c.ExecContext(OwnerReadContext(ctx), `INSERT INTO `+o.config.Receipts+`(migration_id,step_id,epoch,kind,target_id,command_digest,original) VALUES(?,?,?,?,?,?,?)`, s.Plan.ID, maintenanceHead(h.SourceID, h.Sequence), s.Epoch, "inventory", h.SourceID, h.Digest, raw)
	return e
}
func (o *Owner) storeOperation(ctx context.Context, c *sql.Conn, s State, method string, p public.MaintenanceRequest, id string, before []public.MaintenanceCheckpoint, result *public.MaintenanceResult) error {
	digest, e := public.MaintenanceRequestDigest(method, p)
	if e != nil {
		return e
	}
	if before == nil {
		before = []public.MaintenanceCheckpoint{}
	}
	receipt := public.MaintenanceReceipt{ReceiptID: id, OperationID: p.OperationID, CommandDigest: digest, Epoch: strconv.FormatInt(s.Epoch, 10), AcknowledgedAt: timefmt.Format(time.Now()), PayloadDigest: result.Payload.Digest, BeforeCheckpoints: before, AfterCheckpoints: result.Checkpoints}
	result.Receipts = []public.MaintenanceReceipt{receipt}
	result.Receipts[0].ResultDigest, e = public.MaintenanceResultDigest(method, *result)
	if e != nil {
		return e
	}
	if _, e = public.EncodeMaintenanceResult(method, *result); e != nil {
		return e
	}
	requestBytes, e := public.EncodeMaintenanceParams(method, p)
	if e != nil {
		return e
	}
	original, e := json.Marshal(maintenanceOperation{Version: 1, Method: method, Fingerprint: s.Plan.SourceFingerprint, Request: requestBytes, Result: *result})
	if e != nil {
		return e
	}
	_, e = c.ExecContext(OwnerReadContext(ctx), `INSERT INTO `+o.config.Receipts+`(migration_id,step_id,epoch,kind,target_id,command_digest,original) VALUES(?,?,?,?,?,?,?)`, s.Plan.ID, maintenanceStep(p.OperationID), s.Epoch, "inventory", s.Plan.ID, digest, original)
	return e
}
func (o *Owner) operation(ctx context.Context, q rowQuery, s State, method string, p public.MaintenanceRequest) (maintenanceOperation, error) {
	operation, e := o.loadOperation(ctx, q, s, p.OperationID)
	if e != nil {
		return operation, e
	}
	expected, e := public.MaintenanceRequestDigest(method, p)
	if e != nil {
		return operation, e
	}
	if operation.Method != method || operation.Result.Receipts[0].CommandDigest != expected {
		return operation, ErrConflict
	}
	return operation, nil
}
func (o *Owner) loadOperation(ctx context.Context, q rowQuery, s State, id string) (operation maintenanceOperation, err error) {
	var raw []byte
	var stored, kind, target string
	var epoch int64
	err = q.QueryRowContext(OwnerReadContext(ctx), `SELECT epoch,kind,target_id,command_digest,original FROM `+o.config.Receipts+` WHERE migration_id=? AND step_id=?`, s.Plan.ID, maintenanceStep(id)).Scan(&epoch, &kind, &target, &stored, &raw)
	if err != nil {
		return
	}
	if err = jsonstrict.Decode(raw, &operation); err != nil {
		return
	}
	request, e := public.DecodeMaintenanceParams(operation.Method, operation.Request)
	if e != nil {
		return operation, e
	}
	digest, e := public.MaintenanceRequestDigest(operation.Method, request)
	if e != nil {
		return operation, e
	}
	object, e := jsonstrict.Object(raw, []string{"result"})
	if e != nil {
		return operation, e
	}
	operation.Result, e = public.DecodeMaintenanceResponse(operation.Method, request, object["result"])
	if e != nil {
		return operation, e
	}
	r := operation.Result
	if kind != "inventory" || target != s.Plan.ID || epoch < 1 || epoch > s.Epoch || operation.Version != 1 || request.OperationID != id || operation.Fingerprint != s.Plan.SourceFingerprint || digest != stored || len(r.Receipts) != 1 || r.Receipts[0].CommandDigest != stored || r.Receipts[0].Epoch != strconv.FormatInt(epoch, 10) || r.Session.Epoch != r.Receipts[0].Epoch || r.Receipts[0].OperationID != id || !historicalSessionMatches(s, r.Session) || !historicalSessionMatches(s, request.Session) {
		return operation, ErrConflict
	}
	if _, e = public.EncodeMaintenanceResult(operation.Method, r); e != nil {
		return operation, e
	}
	hash, e := public.MaintenanceResultDigest(operation.Method, r)
	if e != nil {
		return operation, e
	}
	if hash != r.Receipts[0].ResultDigest {
		return operation, ErrConflict
	}
	return
}

// OriginalSessionResult returns retained evidence only after validating the live
// epoch and source heads. It never turns a historical response into new effects.
func (p *Session) OriginalSessionResult(ctx context.Context, method string, request public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	err = p.with(ctx, func(c *sql.Conn, s State) error {
		if !sessionMatches(s, request.Session) || request.Session.Epoch != strconv.FormatInt(s.Epoch, 10) && method != public.MethodMaintenanceSessionBegin && method != public.MethodMaintenanceSessionResume {
			return ErrConflict
		}
		op, e := p.owner.operation(ctx, c, s, method, request)
		if e != nil {
			return e
		}
		out = op.Result
		out.Session.Epoch = strconv.FormatInt(s.Epoch, 10)
		return nil
	})
	return
}
