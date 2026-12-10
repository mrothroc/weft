package execproc

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sort"
	"strings"
	"time"
)

// retireAbsent requires t.mu and an accepted complete census. Only absence
// discharges a descendant obligation: a present PID with a conflicting birth
// must reach recordDescendants unchanged and keep uncertainty fail-closed.
func (t *observedCommand) retireAbsent(processes []ProcessIdentity) {
	present := make(map[int]bool, len(processes))
	for _, p := range processes {
		present[p.PID] = true
	}
	// Rebuild without the old capacity so a past population peak does not keep
	// its map allocation alive after the descendants have been proven absent.
	retained := make(map[int]ProcessIdentity)
	for pid, id := range t.owned {
		if pid == t.leader.PID || present[pid] {
			retained[pid] = id
		}
	}
	t.owned = retained
}

// recordDescendants requires t.mu. Only identities present with their retained
// birth can root the current parent chain; topology survives neither PID reuse
// nor a missing birth. Only the original unreaped leader group adds a
// separate ownership proof; after join, group membership grants no ownership.
func (t *observedCommand) recordDescendants(processes []ProcessIdentity) {
	parents := make(map[int]bool)
	for _, p := range processes {
		if old, known := t.owned[p.PID]; known {
			if p.Birth != old.Birth || p.Birth == "" || p.PID <= 1 {
				t.identityAnomaly("retained", p, old)
			} else {
				parents[p.PID] = true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, p := range processes {
			// While Wait runs concurrently, require the leader's exact birth in
			// this census before using its group pin. A sample of a reused
			// group after reap must not acquire ownership during that race.
			groupOwned := t.pinnedLeader && (!t.joining || parents[t.leader.PID]) && p.Group == t.leader.Group && !p.Zombie
			if !parents[p.PID] && !parents[p.ParentPID] && !groupOwned {
				continue
			}
			if p.PID <= 1 || p.Birth == "" {
				t.identityAnomaly("descendant", p, t.owned[p.PID])
				continue
			}
			if old, known := t.owned[p.PID]; known && old.Birth != p.Birth {
				t.identityAnomaly("descendant", p, old)
				continue
			}
			if !p.Zombie || t.owned[p.PID].Birth == "" {
				p.Nonce = t.nonce
				t.owned[p.PID] = p
			}
			if !parents[p.PID] {
				parents[p.PID] = true
				changed = true
			}
		}
	}
}

func boundedSignal(ctx context.Context, signaller ProcessIdentitySignaller, id ProcessIdentity) error {
	result := make(chan error, 1)
	go func() {
		if err := ctx.Err(); err != nil {
			result <- err
			return
		}
		result <- signaller.SignalOwned(ctx, id)
	}()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (t *observedCommand) liveProcesses(rows []ProcessIdentity) ([]ProcessIdentity, []ProcessIdentity, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	var owned, obstruction []ProcessIdentity
	for _, p := range rows {
		if p.Zombie {
			continue
		}
		if old, known := t.owned[p.PID]; known && old.Birth == p.Birth {
			p.Nonce = t.nonce
			owned = append(owned, p)
			obstruction = append(obstruction, p)
		} else if p.Group == t.leader.Group {
			// The initial group can obstruct drain, but does not authorize
			// adopting or signalling a process without a parent-chain proof.
			obstruction = append(obstruction, p)
		}
	}
	return owned, obstruction, t.unknown
}

func survivorReason(rows []ProcessIdentity) string {
	sort.Slice(rows, func(i, j int) bool { return rows[i].PID < rows[j].PID })
	names := make([]string, 0, len(rows))
	for _, p := range rows {
		names = append(names, fmt.Sprintf("pid %d birth %q", p.PID, p.Birth))
	}
	prefix := "owned process remains after join (last observed): "
	reason := prefix + strings.Join(names, ", ")
	if len(reason) > 128 {
		// Keep the last sorted identity visible when the complete roster cannot
		// fit; the residual roster plus leader anchor is in structured evidence.
		return prefix + fmt.Sprintf("survivors=%d; last %s", len(rows), boundedProcessText(names[len(names)-1], 48))
	}
	return reason
}

// WaitObserved joins the direct child, then stops retained live identities and
// independently censuses their disappearance. One cleanup budget covers every
// census and signal request; a successful signal never itself proves a drain.
func WaitObserved(ctx context.Context, cmd *exec.Cmd) (resultErr error) {
	defer func() { resultErr = collectProcessFailure(ctx, resultErr) }()
	if value, ok := observedCommands.Load(cmd); ok {
		t := value.(*observedCommand)
		t.mu.Lock()
		t.joining = true
		t.mu.Unlock()
	}
	waitErr := waitConfiguredCommand(ctx, cmd)
	value, ok := observedCommands.LoadAndDelete(cmd)
	if !ok {
		return waitErr
	}
	t := value.(*observedCommand)
	t.mu.Lock()
	var terminationFailure *ProcessObservationError
	if errors.As(waitErr, &terminationFailure) {
		t.unknown = true
	}
	t.pinnedLeader = false
	t.mu.Unlock()
	t.stop()
	<-t.done
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), processCleanupBudget)
	defer cancel()
	evidence := t.drain(cleanup)
	snapshot := copyProcessEvidence(evidence)
	evidenceCtx, finish := context.WithTimeout(context.WithoutCancel(ctx), processEvidenceBudget)
	defer finish()
	if err := (observationSink{durable: t.observer, local: t.collector}).finished(withProcessFinishFacts(evidenceCtx, t.finishFacts()), evidence); err != nil {
		waitErr = errors.Join(waitErr, &ProcessObservationError{Reason: "PROCESS_EVIDENCE_PERSIST_FAILED", Evidence: snapshot, InitialSample: snapshot.InitialSample, PostJoinSample: snapshot.PostJoinSample, Err: fmt.Errorf("process drain evidence: %w", err)})
	}
	if !evidence.DrainKnown {
		return errors.Join(waitErr, &ProcessObservationError{Reason: "PROCESS_DRAIN_UNCONFIRMED", Evidence: snapshot, InitialSample: snapshot.InitialSample, PostJoinSample: snapshot.PostJoinSample, Err: errors.New(evidence.Reason)})
	}
	return waitErr
}

func (t *observedCommand) drain(ctx context.Context) ProcessEvidence {
	evidence := ProcessEvidence{Nonce: t.nonce, Leader: t.leader, Joined: true}
	attempted := make(map[int]bool)
	signaller, canSignal := t.probe.(ProcessIdentitySignaller)
	var survivors []ProcessIdentity
	outageRetries := 0
	var failedPostJoin *initialSampleTrace
	for {
		sampleCtx, trace := sampleTraceContext(ctx, t.probe)
		rows, err := t.sample(sampleCtx)
		trace.finish(sampleCtx)
		if err != nil {
			failedPostJoin = trace
			if t.recordSampleFailure("post_join_sample", err) && outageRetries < 2 && ctx.Err() == nil {
				outageRetries++
				timer := time.NewTimer(5 * time.Millisecond)
				select {
				case <-ctx.Done():
					timer.Stop()
				case <-timer.C:
				}
				continue
			}
			evidence.Reason = "process census unavailable"
			if len(survivors) > 0 {
				if ctx.Err() != nil {
					evidence.Reason = survivorReason(survivors) + "; process census unavailable"
				} else {
					evidence.Reason += "; " + survivorReason(survivors)
				}
			}
			break
		}
		outageRetries = 0
		owned, live, unknown := t.liveProcesses(rows)
		survivors = live
		if unknown {
			evidence.Reason = "observed process identity/census uncertain"
			break
		}
		if len(live) == 0 {
			evidence.DrainKnown = true
			break
		}
		for _, id := range owned {
			if canSignal && !attempted[id.PID] && ctx.Err() == nil {
				attempted[id.PID] = true
				// Only a subsequent census can establish whether this worked.
				_ = boundedSignal(ctx, signaller, id)
			}
		}
		timer := time.NewTimer(5 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			evidence.Reason = survivorReason(survivors)
		case <-timer.C:
		}
		if evidence.Reason != "" {
			break
		}
	}
	evidence.InitialSample = t.initialSample.snapshot()
	evidence.PostJoinSample = failedPostJoin.snapshot()
	evidence.Reason = t.diagnosticReason(evidence.Reason, evidence.DrainKnown, evidence.InitialSample, evidence.PostJoinSample)
	evidence.Owned = t.ownedSnapshot()
	return evidence
}

// originalGroupQuiescent uses the existing complete census, while the direct
// child remains pinned and unreaped. This is only permission to omit a redundant
// signal; WaitObserved still owns the independent post-join drain receipt.
func originalGroupQuiescent(ctx context.Context, cmd *exec.Cmd) bool {
	value, ok := observedCommands.Load(cmd)
	if !ok {
		return false
	}
	tracked := value.(*observedCommand)
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		ready, err := childExitReady(cmd.Process.Pid)
		if err != nil {
			return false
		}
		if ready {
			rows, err := tracked.sample(ctx)
			if err != nil {
				if ctx.Err() != nil {
					return false
				}
				tracked.recordSampleFailure("termination_sample", err)
			} else {
				_, live, unknown := tracked.liveProcesses(rows)
				quiet := true
				for _, id := range live {
					// WEXITED|WNOWAIT positively establishes only this pinned
					// direct child's quiescence. A conservative census may
					// still retain its row without classifying it as zombie.
					// Every other retained identity/group obstruction must
					// independently be absent or zombie in the complete census.
					if id.PID != tracked.leader.PID || id.Birth != tracked.leader.Birth {
						quiet = false
						break
					}
				}
				if quiet && !unknown && ctx.Err() == nil {
					return true
				}
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-tick.C:
		}
	}
}
