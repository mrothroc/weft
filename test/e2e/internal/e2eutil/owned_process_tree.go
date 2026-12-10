package e2eutil

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
)

// OwnedProcessTree retains identities and exclusive process groups BEFORE stop,
// so reparenting and registry removal cannot erase shutdown evidence. It covers
// ordinary plugin/executor descendants, including executor groups that escape
// the worker group, not adversarial double-fork/setsid daemons.
type OwnedProcessTree struct {
	mu         sync.Mutex
	captureMu  sync.Mutex
	root       int
	identities map[int]runtimeregistry.Entry
	groups     map[int]bool
	readTable  func() (map[int]processInfo, error)
	probe      func(int) (procidentity.Identity, error)
	capture    func(context.Context, int) (procidentity.Identity, error)
	record     func(int)
	unrecord   func(int)
	killGroup  func(int) error
	killPID    func(int) error
}

func ObserveOwnedProcessTree(t *testing.T, pid int, detached bool) *OwnedProcessTree {
	t.Helper()
	tree, err := observeOwnedProcessTreeContext(t.Context(), pid, detached)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

func observeOwnedProcessTreeContext(ctx context.Context, pid int, detached bool) (*OwnedProcessTree, error) {
	if err := validateOwnedID("root PID", pid); err != nil {
		return nil, err
	}
	tree := &OwnedProcessTree{root: pid, identities: map[int]runtimeregistry.Entry{}, groups: map[int]bool{}}
	return observeTreeContext(ctx, tree, detached)
}
func observeTree(tree *OwnedProcessTree, detached bool) (*OwnedProcessTree, error) {
	return observeTreeContext(context.Background(), tree, detached)
}

func observeTreeContext(ctx context.Context, tree *OwnedProcessTree, detached bool) (*OwnedProcessTree, error) {
	if tree == nil {
		return nil, fmt.Errorf("nil owned process tree")
	}
	if err := validateOwnedID("root PID", tree.root); err != nil {
		return tree, err
	}
	pid := tree.root
	table, err := tree.readObservation()
	if err != nil {
		return tree, fmt.Errorf("required process-tree observation: %w", err)
	}
	if info, present := table[pid]; present {
		if err := validateOwnedID("observed root process group", info.pgid); err != nil {
			return tree, err
		}
	}
	if detached && table[pid].pgid != pid {
		return tree, fmt.Errorf("detached worker %d does not own its group", pid)
	}
	return tree, tree.captureObservationContext(ctx, table)
}

// RetainDetachedEntry captures the acknowledged worker even if its launcher
// exited between polling observations. Registry identity alone never proves exit.
func (tree *OwnedProcessTree) RetainDetachedEntry(entry runtimeregistry.Entry) error {
	if err := tree.retainDetachedIdentity(entry); err != nil {
		return err
	}
	table, err := tree.readObservation()
	if err != nil {
		return err
	}
	if table[entry.PID].pgid != entry.PID {
		return fmt.Errorf("worker does not own its detached group")
	}
	return tree.captureObservation(table)
}

// retainDetachedIdentity relies on the private detached-start registry contract,
// and retains cleanup ownership independently of process-table availability.
func (tree *OwnedProcessTree) retainDetachedIdentity(entry runtimeregistry.Entry) error {
	return tree.retainDetachedIdentityContext(context.Background(), entry)
}

func (tree *OwnedProcessTree) retainDetachedIdentityContext(ctx context.Context, entry runtimeregistry.Entry) error {
	if tree == nil {
		return fmt.Errorf("nil owned process tree")
	}
	if err := validateOwnedID("detached worker PID/group", entry.PID); err != nil {
		return err
	}
	tree.mu.Lock()
	stateErr := tree.validateOwnedState()
	tree.mu.Unlock()
	if stateErr != nil {
		return stateErr
	}
	if entry.StartedAt.IsZero() {
		return fmt.Errorf("worker start identity not captured: unset start for pid %d", entry.PID)
	}
	// Do not hold the accumulator lock over a first-exec/exit wait.
	live, err := tree.captureIdentity(ctx, entry.PID)
	if err != nil {
		return fmt.Errorf("worker start identity not captured for pid %d: %w", entry.PID, err)
	}
	if !(procidentity.Identity{StartedAt: entry.StartedAt}).Matches(live) {
		return fmt.Errorf("worker start identity not captured: start changed for pid %d", entry.PID)
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if err := tree.validateOwnedState(); err != nil {
		return err
	}
	// A matching private entry proves cleanup ownership independently of ps.
	tree.identities[entry.PID] = entry
	if !tree.groups[entry.PID] {
		tree.groups[entry.PID] = true
		if err := tree.recordGroup(entry.PID); err != nil {
			return err
		}
	}
	return nil
}

func (tree *OwnedProcessTree) refresh(t *testing.T, table map[int]processInfo) {
	t.Helper()
	if err := tree.captureObservationContext(t.Context(), table); err != nil {
		t.Fatal(err)
	}
}

func (tree *OwnedProcessTree) captureObservation(table map[int]processInfo) error {
	return tree.captureObservationContext(context.Background(), table)
}

func (tree *OwnedProcessTree) captureObservationContext(ctx context.Context, table map[int]processInfo) error {
	if tree == nil {
		return fmt.Errorf("nil owned process tree")
	}
	// Serialize snapshots and commits while leaving tree.mu free during waits.
	tree.captureMu.Lock()
	defer tree.captureMu.Unlock()
	candidates, err := tree.prepareCapture(table)
	if err != nil {
		return err
	}
	for _, pid := range candidates {
		identity, err := tree.captureIdentity(ctx, pid)
		// Terminal evidence answers lifecycle, but cannot erase an independent
		// capture/read failure. Descendant and group proofs remain separate.
		if err != nil && !terminalCaptureOnly(err) {
			return fmt.Errorf("capture owned process %d start identity: %w", pid, err)
		}
		if errors.Is(err, procidentity.ErrProcessGone) {
			continue
		}
		if errors.Is(err, procidentity.ErrProcessExited) {
			var state *procidentity.ProcessStateError
			if errors.As(err, &state) {
				identity = state.Identity
			}
		} else if err != nil {
			return fmt.Errorf("capture owned process %d start identity: %w", pid, err)
		} else if identity.StartedAt.IsZero() {
			return fmt.Errorf("capture owned process %d start identity: unset kernel start", pid)
		}
		tree.mu.Lock()
		stateErr := tree.validateOwnedState()
		if stateErr == nil {
			// Independent registry retention may have committed while we waited.
			if _, exists := tree.identities[pid]; !exists {
				tree.identities[pid] = runtimeregistry.Entry{PID: pid, StartedAt: identity.StartedAt, Exe: identity.Exe}
			}
		}
		tree.mu.Unlock()
		if stateErr != nil {
			return stateErr
		}
	}
	return nil
}

// terminalCaptureOnly permits lifecycle evidence, including a superseded argv
// errno in ProcessStateError, but rejects independent joined capture failures.
func terminalCaptureOnly(err error) bool {
	if errors.Is(err, procidentity.ErrReadError) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	if state, ok := err.(*procidentity.ProcessStateError); ok {
		return state.Kind == procidentity.ErrProcessExited
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, child := range joined.Unwrap() {
			if !terminalCaptureOnly(child) {
				return false
			}
		}
		return true
	}
	if wrapped, ok := err.(interface{ Unwrap() error }); ok {
		return terminalCaptureOnly(wrapped.Unwrap())
	}
	return err == procidentity.ErrProcessGone || err == procidentity.ErrProcessExited
}

func (tree *OwnedProcessTree) prepareCapture(table map[int]processInfo) ([]int, error) {
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if err := tree.validateOwnedState(); err != nil {
		return nil, err
	}
	if err := validateProcessObservation(table); err != nil {
		return nil, err
	}
	owned := map[int]bool{}
	if len(tree.identities) == 0 {
		if _, present := table[tree.root]; !present {
			return nil, fmt.Errorf("known host pid %d absent from initial observation", tree.root)
		}
		owned[tree.root] = true
	}
	for pid, entry := range tree.identities {
		if info, present := table[pid]; present && (info.zombie() || tree.verdict(entry) == runtimeregistry.VerdictMatch) {
			owned[pid] = true
		}
	}
	// Retained exclusive groups include children reparented after an owner exits.
	for pid, info := range table {
		if tree.groups[info.pgid] {
			owned[pid] = true
		}
	}
	changed := true
	for changed {
		changed = false
		for pid, info := range table {
			if !owned[pid] && owned[info.ppid] {
				owned[pid] = true
				changed = true
			}
		}
	}
	for pid := range owned {
		if err := validateOwnedID("observed owned PID", pid); err != nil {
			return nil, err
		}
		if err := validateOwnedID("observed owned process group", table[pid].pgid); err != nil {
			return nil, err
		}
	}
	var candidates []int
	for pid := range owned {
		// Retain an observed exclusive group before the parent can disappear.
		if table[pid].pgid == pid && !tree.groups[pid] {
			tree.groups[pid] = true
			if err := tree.recordGroup(pid); err != nil {
				return nil, err
			}
		}
		if _, exists := tree.identities[pid]; exists {
			continue
		}
		if table[pid].zombie() {
			tree.identities[pid] = runtimeregistry.Entry{PID: pid}
			continue
		}
		candidates = append(candidates, pid)
	}
	return candidates, nil
}

// RequireChildren independently checks capture of the known bundled executable
// and (when nonzero) the executor PID acknowledged by the fixture barrier.
func (tree *OwnedProcessTree) RequireChildren(pluginExecutable string, executorPID int) error {
	tree.mu.Lock()
	defer tree.mu.Unlock()
	found := false
	for pid, entry := range tree.identities {
		if pid != tree.root && strings.TrimSuffix(entry.Exe, " (deleted)") == pluginExecutable && !entry.StartedAt.IsZero() && tree.verdict(entry) == runtimeregistry.VerdictMatch {
			found = true
		}
	}
	if !found {
		return fmt.Errorf("known weft-local plugin child not captured: %s", pluginExecutable)
	}
	if executorPID != 0 {
		entry, found := tree.identities[executorPID]
		if !found || executorPID == tree.root || entry.StartedAt.IsZero() || tree.verdict(entry) != runtimeregistry.VerdictMatch {
			return fmt.Errorf("acknowledged executor pid %d not captured", executorPID)
		}
	}
	return nil
}

// Refresh captures any children created since the initial acknowledgement.
func (tree *OwnedProcessTree) Refresh(t *testing.T) {
	t.Helper()
	table, err := tree.readObservation()
	if err != nil {
		t.Fatalf("refresh owned process tree before stop: %v", err)
	}
	tree.refresh(t, table)
}

// WaitStopped fails closed on an unreadable process table or uncertain identity.
// A gone PID, changed start identity, or observed zombie proves exit; exec
// is not exit. Zombies are exited, pending reap; any live parent still blocks.
func (tree *OwnedProcessTree) WaitStopped(ctx context.Context) error {
	for {
		table, err := tree.readObservation()
		if err != nil {
			return fmt.Errorf("prove owned process-tree exit: %w", err)
		}
		if err := tree.captureObservationContext(ctx, table); err != nil {
			return fmt.Errorf("refresh tree through shutdown: %w", err)
		}
		tree.mu.Lock()
		stopped := true
		for pid, entry := range tree.identities {
			if info, present := table[pid]; present && info.zombie() {
				continue
			}
			verdict := tree.verdict(entry)
			if verdict == runtimeregistry.VerdictGone || verdict == runtimeregistry.VerdictMismatch {
				continue
			}
			stopped = false
		}
		for _, info := range table {
			if tree.groups[info.pgid] && !info.zombie() {
				stopped = false
			}
		}
		if stopped {
			for group := range tree.groups {
				tree.unrecordGroup(group)
			}
			tree.mu.Unlock()
			return nil
		}
		tree.mu.Unlock()
		select {
		case <-ctx.Done():
			return fmt.Errorf("owned process tree %d did not definitively exit: %w", tree.root, ctx.Err())
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// KillOwned is a failure-cleanup fallback, never successful proof of graceful
// exit. Captured exclusive groups reach reparented plugin/executor children.
func (tree *OwnedProcessTree) KillOwned() error {
	if tree == nil {
		return fmt.Errorf("nil owned process tree")
	}
	tree.mu.Lock()
	defer tree.mu.Unlock()
	if err := tree.validateOwnedState(); err != nil {
		return err
	}
	table, err := tree.readObservation()
	if err != nil {
		return fmt.Errorf("verify owned groups before cleanup: %w", err)
	}
	for group := range tree.groups {
		verified := false
		for pid, entry := range tree.identities {
			if info, present := table[pid]; present && info.pgid == group && !info.zombie() && tree.verdict(entry) == runtimeregistry.VerdictMatch {
				verified = true
				break
			}
		}
		if !verified {
			continue // Never signal a recycled group using only its numeric ID.
		}
		if tree.killGroup != nil {
			_ = tree.killGroup(group)
		} else {
			_ = processGroupKill(group)
		}
	}
	for pid, entry := range tree.identities {
		if info, present := table[pid]; present && !info.zombie() && tree.verdict(entry) == runtimeregistry.VerdictMatch {
			if tree.killPID != nil {
				_ = tree.killPID(pid)
			} else if process, err := os.FindProcess(pid); err == nil {
				_ = process.Kill()
			}
		}
	}
	return nil
}

func (tree *OwnedProcessTree) readObservation() (map[int]processInfo, error) {
	read := tree.readTable
	if read == nil {
		read = processTable
	}
	table, err := read()
	if err != nil {
		return nil, err
	}
	if err := validateProcessObservation(table); err != nil {
		return nil, err
	}
	return table, nil
}
func (tree *OwnedProcessTree) probeIdentity(pid int) (procidentity.Identity, error) {
	if tree.probe != nil {
		return tree.probe(pid)
	}
	return procidentity.Probe(pid)
}

// captureIdentity waits only in launch capture; verdict checks stay one-shot.
func (tree *OwnedProcessTree) captureIdentity(ctx context.Context, pid int) (procidentity.Identity, error) {
	if tree.capture != nil {
		return tree.capture(ctx, pid)
	}
	if tree.probe != nil {
		return tree.probe(pid)
	} // Existing unit-test seam.
	return procidentity.Capture(ctx, pid)
}

func (tree *OwnedProcessTree) recordGroup(pid int) error {
	if tree == nil {
		return fmt.Errorf("nil owned process tree")
	}
	if err := validateOwnedID("root PID", tree.root); err != nil {
		return err
	}
	if err := validateOwnedID("registered process group", pid); err != nil {
		return err
	}
	if tree.record != nil {
		tree.record(pid)
	} else {
		RecordDaemonGroup(pid)
	}
	return nil
}
func (tree *OwnedProcessTree) unrecordGroup(pid int) {
	if tree.unrecord != nil {
		tree.unrecord(pid)
	} else {
		UnrecordDaemonGroup(pid)
	}
}
func (tree *OwnedProcessTree) verdict(entry runtimeregistry.Entry) runtimeregistry.Verdict {
	live, err := tree.probeIdentity(entry.PID)
	if errors.Is(err, procidentity.ErrProcessGone) || errors.Is(err, procidentity.ErrProcessExited) {
		return runtimeregistry.VerdictGone
	}
	if err != nil {
		return runtimeregistry.VerdictUncertain
	}
	if entry.StartedAt.IsZero() || live.StartedAt.IsZero() {
		return runtimeregistry.VerdictUncertain
	}
	if (procidentity.Identity{StartedAt: entry.StartedAt}).Matches(procidentity.Identity{StartedAt: live.StartedAt}) {
		return runtimeregistry.VerdictMatch
	}
	return runtimeregistry.VerdictMismatch
}

// ownedProcessPollInterval is also the shutdown observation interval. Ordinary
// descendants created and fully detached between two 10ms polls remain
// unobservable; this is not an adversarial double-fork/setsid guarantee.
const ownedProcessPollInterval = 10 * time.Millisecond

// ObserveThrough starts polling BEFORE the blocking stop/reap operation and
// retains every observed descendant/group through the definitive exit barrier.
func (tree *OwnedProcessTree) ObserveThrough(ctx context.Context, operation func() error) error {
	table, err := tree.readObservation()
	if err != nil {
		return err
	}
	if err := tree.captureObservationContext(ctx, table); err != nil {
		return err
	}
	observeCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		ticker := time.NewTicker(ownedProcessPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-observeCtx.Done():
				done <- nil
				return
			case <-ticker.C:
				table, err := tree.readObservation()
				if err == nil {
					err = tree.captureObservationContext(observeCtx, table)
				}
				if err != nil {
					done <- err
					return
				}
			}
		}
	}()
	operationErr := operation()
	var waitErr error
	if operationErr == nil {
		waitErr = tree.WaitStopped(ctx)
	}
	cancel()
	observationErr := <-done
	if operationErr == nil && waitErr == nil && observationErr == nil {
		// Join the observer before the last barrier so no pending observation
		// can append a retained group after it has been checked and tombstoned.
		waitErr = tree.WaitStopped(ctx)
	}
	return errors.Join(operationErr, waitErr, observationErr)
}

// CleanupThrough attempts the operation while reporting observation failures.
func (tree *OwnedProcessTree) CleanupThrough(ctx context.Context, operation func() error) error {
	called := false
	err := tree.ObserveThrough(ctx, func() error { called = true; return cleanupTerminalRecovery(operation()) })
	if called {
		return err
	}
	// An unavailable initial observation must fail the proof, but cannot prevent
	// best-effort recovery/release/stop from running during failure cleanup.
	operationErr := cleanupTerminalRecovery(operation())
	return errors.Join(err, operationErr, tree.WaitStopped(ctx))
}
