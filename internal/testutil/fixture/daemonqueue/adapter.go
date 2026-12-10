// Package daemonqueue provides a queuecontract.Queue adapter over the
// daemon-free fixture.QueueProvider so test packages that want to
// exercise the generic daemon queue contract can do so without
// dragging the daemon dependency into every fixture consumer.
//
// The adapter implements internal/daemon/queuecontract (not
// internal/daemon): daemon.Queue is a type alias of queuecontract.Queue,
// so the returned queue satisfies both names. Importing only the
// contract keeps this package free of any import on internal/daemon,
// which lets internal/daemon's in-package test files (for example the
// queue-dispatch benchmark) consume this adapter without an import
// cycle, and likewise prevents a transitive cycle for test files that
// already pull in fixture from internal/executor (whose production
// sources are imported by internal/daemon).
package daemonqueue

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"wefthq.dev/weft/internal/daemon/queuecontract"
	"wefthq.dev/weft/internal/testutil/fixture"
)

// Adapter wraps a *fixture.QueueProvider so it satisfies
// queuecontract.Queue (and therefore daemon.Queue, its alias).
type Adapter struct {
	provider *fixture.QueueProvider
}

// Compile-time guarantee that Adapter satisfies queuecontract.Queue.
var _ queuecontract.Queue = (*Adapter)(nil)

// New returns a queuecontract.Queue (identically, a daemon.Queue) backed by
// the given fixture provider.
func New(provider *fixture.QueueProvider) queuecontract.Queue {
	return &Adapter{provider: provider}
}

// Lease selects the first allowed widget in the window (or any when the
// window is empty), marshals the widget as the WorkItem payload, and
// returns a queuecontract.WorkLease. Returns queuecontract.ErrNoWork /
// queuecontract.ErrLeaseUnknown for the corresponding fixture sentinels.
func (a *Adapter) Lease(ctx context.Context, window queuecontract.FrontierWindow) (queuecontract.WorkLease, error) {
	item, err := a.provider.LeaseWindow(ctx, window.IDs)
	if err != nil {
		if errors.Is(err, fixture.ErrNoWork) {
			return queuecontract.WorkLease{}, queuecontract.ErrNoWork
		}
		if errors.Is(err, fixture.ErrLeaseGone) {
			return queuecontract.WorkLease{}, queuecontract.ErrLeaseUnknown
		}
		return queuecontract.WorkLease{}, err
	}
	payload, err := json.Marshal(item.Widget)
	if err != nil {
		return queuecontract.WorkLease{}, err
	}
	return queuecontract.WorkLease{
		LeaseToken: item.LeaseToken,
		Item: queuecontract.WorkItem{
			Key:      item.Widget.ID,
			Kind:     fixture.EntityKindWidget,
			Priority: fixture.DefaultFixturePriority,
			Payload:  json.RawMessage(payload),
			Metadata: copyMetadata(item.Metadata),
		},
		ExpiresAt: a.provider.Deadline(item.LeaseToken),
		Attempt:   item.Attempt,
	}, nil
}

// Ack acknowledges a lease, translating fixture sentinels to contract ones.
func (a *Adapter) Ack(ctx context.Context, leaseToken string) error {
	if err := a.provider.Ack(ctx, leaseToken); err != nil {
		if errors.Is(err, fixture.ErrLeaseGone) {
			return queuecontract.ErrLeaseUnknown
		}
		return err
	}
	return nil
}

// Fail releases a lease as failed, translating fixture sentinels to contract ones.
func (a *Adapter) Fail(ctx context.Context, leaseToken, reason string) error {
	if err := a.provider.Fail(ctx, leaseToken, reason); err != nil {
		if errors.Is(err, fixture.ErrLeaseGone) {
			return queuecontract.ErrLeaseUnknown
		}
		return err
	}
	return nil
}

// Nack releases a lease for retry, translating fixture sentinels to contract ones.
func (a *Adapter) Nack(ctx context.Context, leaseToken, reason string) error {
	if err := a.provider.Nack(ctx, leaseToken, reason); err != nil {
		if errors.Is(err, fixture.ErrLeaseGone) {
			return queuecontract.ErrLeaseUnknown
		}
		return err
	}
	return nil
}

// Extend extends the lease deadline by the given duration.
func (a *Adapter) Extend(ctx context.Context, leaseToken string, by time.Duration) (time.Time, error) {
	next, err := a.provider.Extend(ctx, leaseToken, by)
	if err != nil {
		if errors.Is(err, fixture.ErrLeaseGone) {
			return time.Time{}, queuecontract.ErrLeaseUnknown
		}
		return time.Time{}, err
	}
	return next, nil
}

func copyMetadata(metadata map[string]string) map[string]string {
	if metadata == nil {
		return nil
	}
	copied := make(map[string]string, len(metadata))
	for key, value := range metadata {
		copied[key] = value
	}
	return copied
}
