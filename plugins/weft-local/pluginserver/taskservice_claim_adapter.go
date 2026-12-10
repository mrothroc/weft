package pluginserver

import (
	"context"

	"wefthq.dev/weft/internal/daemon/scheduler"
	weftlocal "wefthq.dev/weft/plugins/weft-local"
	"wefthq.dev/weft/plugins/weft-local/internal/service"
)

// claimOwnerPolicy selects which agent identity claims and releases are
// attributed to. The two policies are intentionally distinct:
// worker leases must release under their own fixed identity so a worker can
// never steal or clear another agent's claim (TaskService returns ErrForbidden
// for that foreign release), while scheduler/lifecycle cleanup releases under
// the current claim holder so daemon-side recovery can pass the ownership gate.
type claimOwnerPolicy int

const (
	// fixedOwner always uses the adapter owner for Claim and Release.
	fixedOwner claimOwnerPolicy = iota
	// currentOwner uses the caller-passed agent for Claim (falling back to the
	// adapter owner) and the task's current holder for Release.
	currentOwner
)

type taskClaimAdapter struct {
	taskSvc       *service.TaskService
	policy        claimOwnerPolicy
	owner         string
	releaseReason string
}

func newTaskClaimAdapter(taskSvc *service.TaskService, policy claimOwnerPolicy, owner, releaseReason string) *taskClaimAdapter {
	return &taskClaimAdapter{
		taskSvc:       taskSvc,
		policy:        policy,
		owner:         owner,
		releaseReason: releaseReason,
	}
}

func (a *taskClaimAdapter) Claim(ctx context.Context, taskID, agentID string) error {
	claimOwner := a.owner
	if a.policy == currentOwner && agentID != "" {
		claimOwner = agentID
	}
	_, err := a.taskSvc.Claim(ctx, taskID, claimOwner)
	return err
}

func (a *taskClaimAdapter) Release(ctx context.Context, taskID string) error {
	current, err := a.taskSvc.Get(ctx, taskID)
	if err != nil {
		return err
	}
	if current.ClaimedBy == "" {
		return nil
	}

	releaseOwner := a.owner
	if a.policy == currentOwner {
		releaseOwner = current.ClaimedBy
	}
	_, err = a.taskSvc.Release(ctx, taskID, releaseOwner, a.releaseReason)
	return err
}

func (a *taskClaimAdapter) MarkFailed(ctx context.Context, taskID, reason string) error {
	_, err := a.taskSvc.FailTask(ctx, taskID, service.TaskClaimClearIntent{Reason: reason, Force: true})
	return err
}

var (
	_ scheduler.TaskClaimer = (*taskClaimAdapter)(nil)
	_ weftlocal.Claimer     = (*taskClaimAdapter)(nil)
)
