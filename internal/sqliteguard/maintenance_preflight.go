package sqliteguard

import (
	"context"
	"os"
	"path/filepath"

	public "wefthq.dev/weft/core/plugin/daemonproto"
)

// PreflightMaintenance is pure: a partial owner cannot open a writer, reserve a
// file or begin a prefix of a multi-owner plan. The owner checks its opaque
// profile; only the complete native callback set can accept it.
func (o *Owner) PreflightMaintenance(method string, request public.MaintenanceRequest) error {
	c := o.config
	if c.Coverage != nil {
		if err := c.Coverage.Preflight(method, request); err != nil {
			return err
		}
		if c.Quiescence == nil {
			return public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", method, request.OperationID, request.Session.SessionID)
		}
	}
	if c.SourcePath == "" || !filepath.IsAbs(c.SourcePath) || filepath.Clean(c.SourcePath) != c.SourcePath || !identifier(c.Control) || !identifier(c.Receipts) || c.Verify == nil || c.CurrentSources == nil || c.Stage == nil || c.Operate == nil || c.Preflight == nil {
		return public.MaintenanceError("METHOD_NOT_SUPPORTED", "maintenance_profile_unsupported", method, request.OperationID, request.Session.SessionID)
	}
	if _, err := public.EncodeMaintenanceParams(method, request); err != nil {
		return err
	}
	if err := c.Preflight(method, request); err != nil {
		return err
	}
	if c.Coverage != nil {
		if err := c.Quiescence(method, request); err != nil {
			return err
		}
	}
	if err := sourceOwnershipPreflight(method, request, c.SourcePath, os.Geteuid(), os.Stat); err != nil {
		return err
	}
	return nil
}

// BeginMaintenanceSession is the only public composition entry for a transport
// Begin. Authentication and whole-cohort preparation remain with the adapter.
func (o *Owner) BeginMaintenanceSession(ctx context.Context, plan Plan, p public.MaintenanceRequest) (*Session, error) {
	if err := o.PreflightMaintenance(public.MethodMaintenanceSessionBegin, p); err != nil {
		return nil, err
	}
	return o.BeginSession(ctx, plan, p)
}

// BeginReservedMaintenanceSession keeps the existing native reservation through
// Begin; a foreign reservation cannot transfer a different owner's fence.
func (o *Owner) BeginReservedMaintenanceSession(ctx context.Context, r *Reservation, plan Plan, p public.MaintenanceRequest) (*Session, error) {
	if err := o.PreflightMaintenance(public.MethodMaintenanceSessionBegin, p); err != nil {
		return nil, err
	}
	if r == nil || r.owner != o {
		return nil, ErrConflict
	}
	return r.BeginSession(ctx, plan, p)
}
