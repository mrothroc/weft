package m0inventory

import (
	"context"
	public "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/plugin"
)

// ObserveExecutables is the inactive native adapter for the host's captured
// executable path and the existing materializer's cache root. It creates nothing.
func ObserveExecutables(ctx context.Context, hostPath, cacheRoot string) (maintenance.ExecutableIdentities, error) {
	return plugin.ObserveExecutableInventory(ctx, hostPath, cacheRoot)
}

// ConfigureProjectCensus binds the existing owners' image evidence to this
// inactive census request. The host path is its captured native executable,
// never a request-provided name or a second environment lookup.
func ConfigureProjectCensus(ctx context.Context, r maintenance.ProjectCensusRequest, cacheRoot string) (maintenance.ProjectCensusRequest, error) {
	inventory, err := ObserveExecutables(ctx, r.Coordinator.Identity.Exe, cacheRoot)
	if err != nil {
		return maintenance.ProjectCensusRequest{}, public.MaintenanceError("CONFLICT", "maintenance_quiescence_unproven", public.MethodMaintenanceSessionBegin, "", "")
	}
	r.Executables = inventory
	return r, nil
}
