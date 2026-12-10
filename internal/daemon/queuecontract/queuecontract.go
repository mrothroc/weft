// Package queuecontract defines the daemon's generic work-queue contract:
// the Queue interface plus the WorkItem / WorkLease / FrontierWindow value
// types and the lease-error sentinels they share.
//
// It sits below internal/daemon so that queue implementations and adapters
// (production plugin backends, test fixtures such as
// internal/testutil/fixture/daemonqueue) can satisfy the contract without
// importing the daemon itself. That direction matters for tests:
// internal/daemon's in-package test files may import an adapter package only
// if that adapter does not import internal/daemon back (Go rejects the
// resulting test import cycle). internal/daemon re-exports every symbol here
// via type aliases, so daemon.Queue, daemon.WorkLease, etc. remain the
// canonical names for callers and are type-identical to the definitions in
// this package.
//
// The package remains a domain-neutral host queue contract. Queue, its lease
// authority and error sentinels describe host behavior and stay internal.
// WorkItem and FrontierWindow here are queue values; the owned transport records
// used by providers are declared in core/plugin/daemonproto. Host protocol
// adapters convert explicitly in both directions, so publishing the existing
// wire shape does not publish queue selection, renewal, fencing, persistence or
// recovery policy. Providers import the public declarations rather than copying
// this package or its records. The separate queue migration consumes that same
// public wire contract.
package queuecontract

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

var (
	// ErrNoWork reports that a queue has no item available for the caller's
	// frontier window.
	ErrNoWork = errors.New("no work available")

	// ErrLeaseConflict reports that an item cannot be leased because another
	// live lease already owns the same key.
	ErrLeaseConflict = errors.New("lease conflict")

	// ErrLeaseUnknown reports that the provided lease token does not name a live
	// lease known to the queue.
	ErrLeaseUnknown = errors.New("lease unknown")
)

// WorkItem is the daemon's generic unit of work.
//
// Keeping this type small and domain-free lets plugin implementations
// describe any unit through Kind, Engine, Payload, and Metadata without
// coupling the daemon to plugin-owned models.
type WorkItem struct {
	Key      string            `json:"key"`
	Kind     string            `json:"kind"`
	Engine   string            `json:"engine,omitempty"`
	Priority int               `json:"priority"`
	Payload  json.RawMessage   `json:"payload"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

// FrontierWindow scopes lease selection without giving the daemon ownership of
// any plugin domain. An empty window is intentionally valid and means the queue
// may choose from all available items.
type FrontierWindow struct {
	IDs []string `json:"ids,omitempty"`
}

// WorkLease is the queue-issued claim over a WorkItem.
//
// LeaseToken is the opaque handle used for later Ack, Fail, Nack, and Extend
// calls. ExpiresAt lets the caller plan renewal before the queue reclaims the
// item, while Attempt records how many times this item has been issued.
type WorkLease struct {
	AcquisitionID     string    `json:"acquisition_id,omitempty"`
	Generation        string    `json:"generation,omitempty"`
	ProviderNamespace string    `json:"provider_namespace,omitempty"`
	RepoRoot          string    `json:"repo_root,omitempty"`
	LeaseToken        string    `json:"lease_token"`
	Item              WorkItem  `json:"item"`
	ExpiresAt         time.Time `json:"expires_at"`
	Attempt           int       `json:"attempt"`
}

// Queue is the daemon-facing frontier contract.
//
// Callers lease one item at a time, acknowledge completed leases, fail leases
// terminally with a caller-visible reason, nack leases non-terminally so they
// can be retried, and extend live leases when execution needs more time.
type Queue interface {
	Lease(ctx context.Context, window FrontierWindow) (WorkLease, error)
	Ack(ctx context.Context, leaseToken string) error
	Fail(ctx context.Context, leaseToken, reason string) error
	// Nack returns a leased item to the queue WITHOUT terminally failing it, so a
	// transient dispatch error can be retried on a later tick. Unlike Fail (which
	// is terminal — it marks the underlying work failed), Nack releases the lease /
	// claim and leaves the item eligible for re-lease. reason is recorded for
	// observability. Implementations MUST preserve attempt accounting so a retried
	// item's Attempt keeps incrementing.
	Nack(ctx context.Context, leaseToken, reason string) error
	Extend(ctx context.Context, leaseToken string, by time.Duration) (time.Time, error)
}
