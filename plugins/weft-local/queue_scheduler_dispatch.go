package weftlocal

import (
	"context"

	"wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/scheduler"
	"wefthq.dev/weft/plugins/weft-local/storage"
)

// LeaseWithReservation extends the existing frontier authority with durable
// grant-or-negative resolution. Selection policy remains SelectWork.
func (p *SDLCQueueProvider) LeaseWithReservation(ctx context.Context, request daemonproto.SchedulerLeaseParams) (daemonproto.SchedulerLeaseResult, error) {
	port, ok := p.store.(storage.SchedulerLifecycleStore)
	full, fullOK := p.store.(storage.Store)
	if !ok || !fullOK {
		return daemonproto.SchedulerLeaseResult{}, &storage.UnsupportedCapabilityError{Capability: "scheduler_lifecycle"}
	}
	// Discovery is a hint. The writer callback below repeats selection against
	// the admitted store after checking the durable reservation fence.
	if request.Action == "acquire" {
		if _, _, _, err := p.listWork(ctx, daemon.FrontierWindow{IDs: request.Window.IDs}); err != nil {
			return daemonproto.SchedulerLeaseResult{}, err
		}
	}
	considered := make(map[string]bool)
	return port.ResolveSchedulerLease(ctx, request, p.agentID, p.leaseTTL, p.clock, func(tx storage.Store) (daemonproto.WorkItem, error) {
		var candidates []scheduler.WorkCandidate
		var deps []scheduler.WorkDep
		var err error
		if len(request.Window.IDs) == 0 {
			candidates, deps, err = ListAllOpenWork(ctx, tx)
		} else {
			candidates, deps, err = ListWorkForScopes(ctx, tx, request.Window.IDs)
		}
		if err != nil {
			return daemonproto.WorkItem{}, err
		}
		eligible := scheduler.SelectWork(scopeIDsForWindow(request.Window.IDs, candidates), candidates, deps)
		selected := ""
		for _, id := range eligible {
			if !considered[id] {
				selected = id
				considered[id] = true
				break
			}
		}
		if selected == "" {
			return daemonproto.WorkItem{}, nil
		}
		candidate, ok := findCandidate(candidates, selected)
		if !ok {
			return daemonproto.WorkItem{}, daemon.ErrLeaseConflict
		}
		payload, err := p.buildLeasePayload(candidate.ID, candidate)
		if err != nil {
			return daemonproto.WorkItem{}, err
		}
		return daemonproto.WorkItem{Key: candidate.ID, Kind: "weftlocal.sdlc-task", Priority: candidate.PriorityRank, Payload: payload, Metadata: map[string]string{"release_id": candidate.ScopeID, "task_id": candidate.ID}}, nil
	}, func(tx storage.Store, item daemonproto.WorkItem) error {
		_, err := p.taskService(full).InTransaction(tx).Claim(ctx, item.Key, p.agentID)
		return err
	})
}
