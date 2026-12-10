package e2eutil

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"testing"
	"time"
)

// runObservedLaunch installs cleanup before starting and observes the launcher
// throughout readiness, retaining detached children even on a failed command.
func runObservedLaunch(ctx context.Context, register func(func()), start func() (int, <-chan struct{}, func() error, error), observe func(int) (*OwnedProcessTree, error), fallback func(int), recoverEntries ...func(*OwnedProcessTree) error) (*OwnedProcessTree, error) {
	return runObservedLaunchWithTeardown(ctx, register, start, observe, nil, fallback, recoverEntries...)
}

// runObservedLaunchWithTeardown installs one cleanup before launch. Its fixture
// teardown runs before the launcher fallback regardless of t.Cleanup LIFO order.
func runObservedLaunchWithTeardown(ctx context.Context, register func(func()), start func() (int, <-chan struct{}, func() error, error), observe func(int) (*OwnedProcessTree, error), graceful func(*OwnedProcessTree) error, fallback func(int), recoverEntries ...func(*OwnedProcessTree) error) (*OwnedProcessTree, error) {
	var tree *OwnedProcessTree
	var pid int
	register(func() {
		if graceful != nil {
			if err := graceful(tree); err != nil {
				fallback(pid)
			}
		}
		if tree == nil {
			if pid > 1 {
				fallback(pid)
			}
			return
		}
		for _, recover := range recoverEntries {
			_ = recover(tree)
		}
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if tree.WaitStopped(cleanup) != nil {
			_ = tree.KillOwned()
			fallback(pid) // Forced cleanup is reported even if the drain succeeds.
			drain, cancelDrain := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancelDrain()
			if err := tree.WaitStopped(drain); err != nil {
				fallback(pid)
			}
		}
	})
	var done <-chan struct{}
	var wait func() error
	var err error
	pid, done, wait, err = start()
	if err != nil {
		return nil, err
	}
	if err := validateOwnedID("spawned launcher PID/group", pid); err != nil {
		return nil, err
	}
	finalize := func(observationErr error) (*OwnedProcessTree, error) {
		// Initial and continuing observations share the same acknowledgement barrier.
		// An observation failure must not cancel a still-starting launcher early.
		select {
		case <-done:
			observationErr = errors.Join(observationErr, wait())
		case <-ctx.Done():
			observationErr = errors.Join(observationErr, ctx.Err())
		}
		for _, recover := range recoverEntries {
			observationErr = errors.Join(observationErr, recover(tree))
		}
		return tree, observationErr
	}
	tree, err = observe(pid)
	if err != nil {
		return finalize(err)
	}
	for {
		table, err := tree.readObservation()
		if err != nil {
			return finalize(err)
		}
		if err := tree.captureObservationContext(ctx, table); err != nil {
			return finalize(err)
		}
		select {
		case <-done:
			return tree, wait()
		case <-ctx.Done():
			return tree, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}

// RunObservedCommand records the launcher and every observed detached group with
// the watchdog before readiness can fail. Cleanup is registered before Start
// and runs graceful teardown before its identity-verified forced fallback.
func RunObservedCommand(t *testing.T, ctx context.Context, command *exec.Cmd, graceful func(*OwnedProcessTree) error, recoverEntries ...func(*OwnedProcessTree) error) (*OwnedProcessTree, error) {
	t.Helper()
	if _, err := processTable(); err != nil {
		return nil, fmt.Errorf("prelaunch process observation: %w", err)
	}
	return runObservedLaunchWithTeardown(ctx, t.Cleanup, func() (int, <-chan struct{}, func() error, error) {
		done, wait, err := StartInProcessGroup(command)
		if err != nil {
			return 0, nil, nil, err
		}
		return command.Process.Pid, done, wait, nil
	}, func(pid int) (*OwnedProcessTree, error) {
		return observeOwnedProcessTreeContext(ctx, pid, false)
	}, graceful, func(pid int) {
		t.Errorf("run-owned launcher %d needed unprovable cleanup", pid)
	}, recoverEntries...)
}
