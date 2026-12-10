//go:build darwin || linux

package procidentity

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor/executortest"
)

// A cancellation or deadline that lands after cmd.Start but before the
// launch's identity capture must not leave the launch unproven. The process
// was started and is ours; cancelling the run stops the work, not the
// bookkeeping that proves the child joined and the group drained. Before this,
// Capture ran under the run's own context: under load a cancel in that window
// made Capture fail, the launch became "launch identity uncertain", and no
// drain could ever be claimed.
//
// The barrier is exact: the probe cancels the run as Capture begins, then
// captures through the real execution probe.
func TestObservedLaunchCancelledAtCaptureStillProvesDrain(t *testing.T) {
	// The second case pins the Started half: its observer honours its context
	// the way both production durable observers do, so it is red if Started is
	// written on the run's own context again.
	t.Run("observer-ignores-context", func(t *testing.T) {
		observer := &captureObserver{}
		testCancelledAtCapture(t, observer, observer)
	})
	t.Run("observer-honours-context", func(t *testing.T) {
		observer := &ctxStartedObserver{}
		testCancelledAtCapture(t, observer, &observer.captureObserver)
	})
}

func testCancelledAtCapture(t *testing.T, observer execproc.ProcessObserver, record *captureObserver) {
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nexec sleep 30\n")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	probe := captureProbe{
		capture: func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
			cancel()
			return ExecutionProbe{}.Capture(ctx, pid)
		},
		census: ExecutionProbe{}.Census,
	}
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe)
	result := execproc.Run(ctx, execproc.Spec{Binary: binary, Dir: t.TempDir()})
	if result.Class != execproc.Cancelled {
		t.Errorf("run class = %v (err %v), want Cancelled", result.Class, result.Err)
	}
	if record.started.PID <= 1 || record.started.Birth == "" {
		t.Errorf("launch identity was not captured and recorded as Started after the cancel: %+v (run error %v)", record.started, result.Err)
	}
	if !record.finished.Joined || !record.finished.DrainKnown {
		t.Fatalf("cancelled launch lacks positive joined census proof: %+v (run error %v)", record.finished, result.Err)
	}
}

// ctxStartedObserver records like captureObserver, but its Started honours
// its context the way both production durable observers do: a cancelled
// context fails the write.
type ctxStartedObserver struct{ captureObserver }

func (o *ctxStartedObserver) Started(ctx context.Context, id execproc.ProcessIdentity) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return o.captureObserver.Started(ctx, id)
}

// slowStartedObserver records like captureObserver, but its Started write
// takes delay (or blocks until its context ends when delay is negative), and
// it honours its context as the observer contract requires.
type slowStartedObserver struct {
	captureObserver
	delay time.Duration
}

func (o *slowStartedObserver) Started(ctx context.Context, id execproc.ProcessIdentity) error {
	if o.delay < 0 {
		<-ctx.Done()
		return ctx.Err()
	}
	select {
	case <-time.After(o.delay):
	case <-ctx.Done():
		return ctx.Err()
	}
	return o.captureObserver.Started(ctx, id)
}

// slowCapture delays the real capture by delay, honouring its context.
func slowCapture(delay time.Duration) func(context.Context, int) (execproc.ProcessIdentity, error) {
	return func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return execproc.ProcessIdentity{}, ctx.Err()
		}
		return ExecutionProbe{}.Capture(ctx, pid)
	}
}

// A live, uncancelled run whose capture and Started write together take longer
// than one launch-proof budget, but each well within its own, still proves its
// launch and claims drain: the Started write gets its own budget rather than
// whatever the capture left over. Red when capture and Started share a single
// budget (2.5 s + 3 s exceeds 5 s).
func TestObservedLaunchSlowStartedOnLiveRunStillProvesDrain(t *testing.T) {
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nexit 0\n")
	observer := &slowStartedObserver{delay: 3 * time.Second}
	probe := captureProbe{capture: slowCapture(2500 * time.Millisecond), census: ExecutionProbe{}.Census}
	ctx := execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(t.Context(), observer), probe)
	result := execproc.Run(ctx, execproc.Spec{Binary: binary, Dir: t.TempDir()})
	if result.Class != execproc.Success {
		t.Fatalf("live run with a slow but healthy Started write failed: class=%v err=%v evidence=%+v", result.Class, result.Err, observer.finished)
	}
	if observer.started.PID <= 1 || !observer.finished.Joined || !observer.finished.DrainKnown {
		t.Fatalf("live run with a slow Started write lacks positive joined census proof: started=%+v finished=%+v", observer.started, observer.finished)
	}
}

// A cancelled run's launch proof is bounded: when the observer's Started write
// cannot complete, the proof fails within its budget as an uncertain launch
// that never claims drain, and the run returns instead of hanging. Capture and
// Started have separate budgets, so the worst case is a capture that nearly
// uses its budget followed by a Started write that uses all of its own: about
// 10 s, plus the cleanup census and Finished budgets. Both cases assert that
// stated bound.
func TestObservedLaunchCancelledProofIsBounded(t *testing.T) {
	for _, tc := range []struct {
		name         string
		captureDelay time.Duration
	}{
		{"started-blocks", 0},
		{"worst-case-capture-then-started", 4500 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) { testCancelledProofIsBounded(t, tc.captureDelay) })
	}
}

// launchProofWorstCase is the stated worst-case return delay of a cancelled
// run's launch proof: Capture and Started each up to core/execproc's
// launchProofBudget (5 s), plus the uncertain-launch cleanup census under
// processCleanupBudget (2 s), plus the Finished record under
// processEvidenceBudget (5 s), plus 1 s of slack.
const launchProofWorstCase = 2*5*time.Second + 2*time.Second + 5*time.Second + time.Second

func testCancelledProofIsBounded(t *testing.T, captureDelay time.Duration) {
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nexec sleep 30\n")
	observer := &slowStartedObserver{delay: -1}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	probe := captureProbe{
		capture: func(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
			cancel()
			return slowCapture(captureDelay)(ctx, pid)
		},
		census: ExecutionProbe{}.Census,
	}
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe)
	// Generous hang bound, not a speed assumption: only a missing bound
	// reaches it, and it fails as this test's own error.
	hang := time.Minute
	if deadline, ok := t.Deadline(); ok && time.Until(deadline)-5*time.Second < hang {
		hang = time.Until(deadline) - 5*time.Second
	}
	done := make(chan execproc.Result, 1)
	start := time.Now()
	go func() { done <- execproc.Run(ctx, execproc.Spec{Binary: binary, Dir: t.TempDir()}) }()
	var result execproc.Result
	select {
	case result = <-done:
	case <-time.After(hang):
		t.Fatalf("cancelled run's launch proof did not return within the hang bound (%s): the post-cancel proof is unbounded", hang)
	}
	elapsed := time.Since(start)
	if elapsed > launchProofWorstCase {
		t.Fatalf("cancelled run's launch proof returned after %s, beyond the stated worst case %s (Capture then Started budgets plus cleanup)", elapsed, launchProofWorstCase)
	}
	if result.Class == execproc.Success {
		t.Fatalf("cancelled run with an unwritable Started record succeeded: %+v", result)
	}
	if !observer.finished.Joined || observer.finished.DrainKnown {
		t.Fatalf("bounded failed proof must join and must not claim drain: %+v", observer.finished)
	}
	if !strings.Contains(observer.finished.Reason, "launch identity uncertain") {
		t.Fatalf("bounded failed proof must be an uncertain launch, got reason %q", observer.finished.Reason)
	}
	t.Logf("post-cancel proof failed within its bound after %s (worst case %s): %v", elapsed, launchProofWorstCase, result.Err)
}
