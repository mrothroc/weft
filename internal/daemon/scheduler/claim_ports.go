package scheduler

import "context"

// TaskClaimReleaser is the narrow capability for releasing a held claim.
// Components that only ever return a task to the queue (the session timeout
// detector, the local task source on Complete/Escalate) depend on this rather
// than the full TaskClaimer so a backend that cannot Claim/MarkFailed is not
// forced to advertise those operations.
type TaskClaimReleaser interface {
	Release(ctx context.Context, taskID string) error
}

// TaskFailureMarker is the narrow capability for marking a task failed.
type TaskFailureMarker interface {
	MarkFailed(ctx context.Context, taskID, reason string) error
}

// TaskClaimer is the composed claim/release/fail capability used by the
// task sources that own the full claim
// lifecycle for a dispatched task. It embeds the narrow role interfaces so a
// composed claimer also satisfies the release-only / fail-only consumers.
type TaskClaimer interface {
	Claim(ctx context.Context, taskID, agentID string) error
	TaskClaimReleaser
	TaskFailureMarker
}
