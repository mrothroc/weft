package e2eutil

import (
	"context"
	"errors"
	"fmt"
	"time"

	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// DetachedWorkerRecovery tracks a private run's discovered worker and retention.
type DetachedWorkerRecovery struct {
	WorkersDir   string
	Entry        runtimeregistry.Entry
	Retained     bool
	RetryTimeout time.Duration
	List         func() ([]runtimeregistry.Entry, error)
}

// detachedRetentionError keeps recovery's terminal result distinguishable from
// independent teardown failures joined alongside it.
type detachedRetentionError struct {
	worker string
	pid    int
	err    error
}

func (e *detachedRetentionError) Error() string {
	return fmt.Sprintf("recover detached-start identity (retention, worker %s pid %d): %v", e.worker, e.pid, e.err)
}

func (e *detachedRetentionError) Unwrap() error { return e.err }

// cleanupTerminalRecovery removes only a positively terminal recovery result.
// The caller must still prove the whole tree stopped. Unknown read/context
// failures and every independent joined error remain failures.
func cleanupTerminalRecovery(err error) error {
	if retention, ok := err.(*detachedRetentionError); ok {
		var read *procidentity.ReadError
		terminal := errors.Is(retention, procidentity.ErrProcessExited) || errors.Is(retention, procidentity.ErrProcessGone)
		if terminal && !errors.As(retention, &read) && !errors.Is(retention, context.Canceled) && !errors.Is(retention, context.DeadlineExceeded) {
			return nil
		}
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		var remaining []error
		for _, child := range joined.Unwrap() {
			remaining = append(remaining, cleanupTerminalRecovery(child))
		}
		return errors.Join(remaining...)
	}
	return err
}

// Recover discovers a private worker and independently retains its identity.
// A later cleanup invocation can retry a previous read failure with new evidence;
// one invocation never blindly retries an unexplained identity failure.
func (recovery *DetachedWorkerRecovery) Recover(tree *OwnedProcessTree) error {
	return recovery.RecoverContext(context.Background(), tree)
}

// RecoverContext bounds discovery by both the recovery cap and caller deadline.
// A discovered terminal/unreadable identity is returned, never retried into life.
func (recovery *DetachedWorkerRecovery) RecoverContext(parent context.Context, tree *OwnedProcessTree) error {
	if tree == nil {
		return fmt.Errorf("cannot recover detached worker into nil process tree")
	}
	if recovery == nil {
		return fmt.Errorf("nil detached worker recovery")
	}
	if err := validateOwnedID("recovery tree root PID", tree.root); err != nil {
		return err
	}
	if recovery.Entry.WorkerID != "" {
		if err := validateOwnedID("recovered worker PID/group", recovery.Entry.PID); err != nil {
			return err
		}
	}
	if recovery.Retained {
		return nil
	}
	timeout := recovery.RetryTimeout
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("recover detached-start identity (discovery): %w", err)
		}
		if recovery.Entry.WorkerID == "" {
			list := recovery.List
			if list == nil {
				list = func() ([]runtimeregistry.Entry, error) {
					registry, err := runtimeregistry.NewAt(recovery.WorkersDir)
					if err != nil {
						return nil, err
					}
					return registry.List()
				}
			}
			entries, err := list()
			if err != nil {
				return err
			}
			if len(entries) > 1 {
				return fmt.Errorf("private detached registry has multiple entries")
			}
			if len(entries) == 1 {
				if err := validateOwnedID("recovered worker PID/group", entries[0].PID); err != nil {
					return err
				}
				recovery.Entry = entries[0]
			}
		}
		if recovery.Entry.WorkerID != "" {
			if err := tree.retainDetachedIdentityContext(ctx, recovery.Entry); err != nil {
				return &detachedRetentionError{worker: recovery.Entry.WorkerID, pid: recovery.Entry.PID, err: err}
			}
			recovery.Retained = true
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("recover detached-start identity (discovery): %w", ctx.Err())
		case <-time.After(ownedProcessPollInterval):
		}
	}
}
