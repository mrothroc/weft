package sqliteguard

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"strconv"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// Execute invokes an owner-installed, closed native operation under the live
// session writer. Effects, native receipts, source checkpoints and the complete
// original response commit together. No transport callback or SQL is accepted.
func (p *Session) Execute(ctx context.Context, method string, request public.MaintenanceRequest) (out public.MaintenanceResult, err error) {
	if method != public.MethodMaintenanceProgress && method != public.MethodMaintenanceSnapshot {
		return out, ErrConflict
	}
	if _, err = public.EncodeMaintenanceParams(method, request); err != nil {
		return
	}
	if p.owner.config.Operate == nil {
		return out, ErrConflict
	}
	for _, command := range request.Commands {
		digest, e := public.MaintenancePreparedCommandDigest(command)
		if e != nil {
			return out, e
		}
		if digest != command.Digest {
			return out, ErrConflict
		}
	}
	err = p.withCurrent(ctx, func(c *sql.Conn, s State, before []public.MaintenanceCheckpoint) error {
		if s.Plan.Maintenance == nil || !sessionMatches(s, request.Session) || request.Session.Epoch != strconv.FormatInt(s.Epoch, 10) {
			return ErrConflict
		}
		original, e := p.owner.operation(ctx, c, s, method, request)
		if e == nil {
			out = original.Result
			out.Session = request.Session
			out.Checkpoints = before
			return nil
		}
		if !errors.Is(e, sql.ErrNoRows) {
			return e
		}
		if method == public.MethodMaintenanceProgress && request.Mode == "apply" {
			if e = p.owner.validatePreparedCommand(ctx, c, s, request.Commands[0], before); e != nil {
				return e
			}
		}
		id := "receipt:" + public.MaintenanceBytesDigest([]byte(request.Session.SessionID+":"+request.OperationID))
		afterStage := before
		if method == public.MethodMaintenanceProgress && request.Mode == "prepare" && p.owner.config.Stage != nil {
			if e = p.owner.config.Stage(OwnerReadContext(ctx), c, s, request); e != nil {
				return e
			}
			afterStage, e = p.owner.nextHeads(ctx, c, s, before, id)
			if e != nil {
				return e
			}
		}
		result, e := p.owner.config.Operate(OwnerReadContext(ctx), c, s, method, request, afterStage)
		if e != nil {
			return e
		}
		after, e := p.owner.nextHeads(ctx, c, s, before, id)
		if e != nil {
			return e
		}
		if method == public.MethodMaintenanceSnapshot && !reflect.DeepEqual(before, after) {
			return ErrConflict
		}
		if method == public.MethodMaintenanceProgress && request.Mode == "prepare" {
			if !reflect.DeepEqual(afterStage, after) {
				return ErrConflict
			}
			for _, command := range result.Commands {
				digest, e := public.MaintenancePreparedCommandDigest(command)
				if e != nil {
					return e
				}
				if command.Digest != digest || command.Target != request.Session.Target || command.Plan != request.Session.Plan || command.SessionID != request.Session.SessionID || command.PrincipalID != request.Session.PrincipalID || !reflect.DeepEqual(command.ExpectedCheckpoints, after) {
					return ErrConflict
				}
			}
		}
		actual, e := p.owner.read(ctx, c)
		if e != nil {
			return e
		}
		if actual.Epoch != s.Epoch || actual.Phase != s.Phase || !reflect.DeepEqual(actual.Plan, s.Plan) {
			return ErrConflict
		}
		result.Version = public.MaintenanceVersion
		result.Session = request.Session
		result.Phase = s.Phase
		result.Checkpoints = after
		if e = p.owner.storeOperation(ctx, c, s, method, request, id, before, &result); e != nil {
			return e
		}
		for _, head := range after {
			if !containsCheckpoint(before, head) {
				if e = p.owner.storeHead(ctx, c, s, head); e != nil {
					return e
				}
			}
		}
		out = result
		return nil
	})
	return
}
func (o *Owner) validatePreparedCommand(ctx context.Context, q ownerQuery, s State, command public.MaintenanceCommand, heads []public.MaintenanceCheckpoint) error {
	preparation, e := o.findOperation(ctx, q, s, `$.result.commands[0].command_id`, command.CommandID)
	if e != nil {
		return e
	}
	request, e := public.DecodeMaintenanceParams(preparation.Method, preparation.Request)
	if e != nil {
		return e
	}
	if preparation.Method != public.MethodMaintenanceProgress || request.Mode != "prepare" || len(preparation.Result.Commands) != 1 || !reflect.DeepEqual(preparation.Result.Commands[0], command) || !reflect.DeepEqual(command.ExpectedCheckpoints, heads) {
		return ErrConflict
	}
	if command.Target != s.Plan.Maintenance.Session.Target || command.Plan != s.Plan.Maintenance.Session.Plan || command.SessionID != s.Plan.Maintenance.Session.SessionID || command.PrincipalID != s.Plan.Maintenance.Session.PrincipalID {
		return ErrConflict
	}
	return nil
}
func (o *Owner) nextHeads(ctx context.Context, c *sql.Conn, s State, before []public.MaintenanceCheckpoint, receipt string) ([]public.MaintenanceCheckpoint, error) {
	current, e := o.config.CurrentSources(OwnerReadContext(ctx), c, s.Plan)
	if e != nil {
		return nil, e
	}
	registered, e := registeredScopeSources(s.Plan.Maintenance.Sources, checkpointSourceIDs(before))
	if e != nil {
		return nil, e
	}
	if len(current) != len(registered) {
		return nil, ErrConflict
	}
	after := append([]public.MaintenanceCheckpoint{}, before...)
	for i, h := range before {
		var source public.MaintenanceSource
		found := false
		for _, candidate := range current {
			if candidate.SourceID == h.SourceID {
				if found {
					return nil, ErrConflict
				}
				source = candidate
				found = true
			}
		}
		if !found {
			return nil, ErrConflict
		}
		var original public.MaintenanceSource
		for _, candidate := range registered {
			if candidate.SourceID == h.SourceID {
				original = candidate
			}
		}
		if source.Identity != h.SourceIdentity || source.OwnerID != original.OwnerID || source.StoreID != original.StoreID || source.Root != original.Root || !reflect.DeepEqual(source.Aliases, original.Aliases) || !source.PreconditionsClear || source.SchemaDigest != h.SchemaDigest {
			return nil, ErrConflict
		}
		if source.LogicalDigest == h.SourceDigest && source.ExportDigest == h.ExportDigest {
			continue
		}
		if h.Sequence >= 1<<53-1 {
			return nil, ErrConflict
		}
		h.Sequence++
		h.ParentDigest = after[i].Digest
		h.SourceDigest = source.LogicalDigest
		h.ExportDigest = source.ExportDigest
		h.CauseReceiptID = receipt
		h.Digest, e = public.MaintenanceCheckpointDigest(h)
		if e != nil {
			return nil, e
		}
		after[i] = h
	}
	return after, nil
}
