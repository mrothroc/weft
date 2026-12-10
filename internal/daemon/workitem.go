package daemon

import (
	"wefthq.dev/weft/internal/daemon/queuecontract"
)

// The daemon's generic work-queue contract is defined in
// internal/daemon/queuecontract so queue adapters (including test fixtures
// such as internal/testutil/fixture/daemonqueue) can implement it without
// importing the daemon package itself. The symbols below are type aliases (=)
// and shared sentinel values, NOT new declarations: daemon.Queue,
// daemon.WorkLease, daemon.WorkItem, and daemon.FrontierWindow are
// type-identical to their queuecontract counterparts, and
// errors.Is(err, daemon.ErrNoWork) etc. match errors produced against the
// queuecontract sentinels. The daemon's public API is unchanged.

type (
	// WorkItem is the daemon's generic unit of work. See queuecontract.WorkItem.
	WorkItem = queuecontract.WorkItem

	// FrontierWindow scopes lease selection. See queuecontract.FrontierWindow.
	FrontierWindow = queuecontract.FrontierWindow

	// WorkLease is the queue-issued claim over a WorkItem. See
	// queuecontract.WorkLease.
	WorkLease = queuecontract.WorkLease

	// Queue is the daemon-facing frontier contract. See queuecontract.Queue.
	Queue = queuecontract.Queue
)

var (
	// ErrNoWork reports that a queue has no item available for the caller's
	// frontier window.
	ErrNoWork = queuecontract.ErrNoWork

	// ErrLeaseConflict reports that an item cannot be leased because another
	// live lease already owns the same key.
	ErrLeaseConflict = queuecontract.ErrLeaseConflict

	// ErrLeaseUnknown reports that the provided lease token does not name a live
	// lease known to the queue.
	ErrLeaseUnknown = queuecontract.ErrLeaseUnknown
)
