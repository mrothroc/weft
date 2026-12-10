package executor

import (
	"errors"
)

// Error codes returned by TaskSource methods.
var (
	// ErrNoTasks indicates no tasks are available for leasing. The worker
	// should back off and retry.
	ErrNoTasks = errors.New("no tasks available")

	// ErrNotRegistered indicates the worker identity is unknown. The worker
	// must call Register before any other operation.
	ErrNotRegistered = errors.New("worker not registered")

	// ErrUnhealthy indicates the worker missed heartbeats and has been marked
	// unhealthy. The worker must re-register.
	ErrUnhealthy = errors.New("worker unhealthy")

	// ErrRegistrationBusy indicates the coordinator could not admit this
	// registration right now and asked for it to be sent again. The worker
	// waits and registers again; every other registration error is final.
	ErrRegistrationBusy = errors.New("worker registration busy")

	// ErrLeaseExpired indicates the lease was revoked (timeout or
	// reassignment). The worker must stop execution and clean up.
	ErrLeaseExpired = errors.New("lease expired")

	// ErrLeaseNotFound indicates the lease token is invalid or unknown.
	ErrLeaseNotFound = errors.New("lease not found")
)
