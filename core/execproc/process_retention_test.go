//go:build darwin || linux

package execproc

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

type retentionRequest struct {
	scope ProcessCensusScope
	reply chan []ProcessIdentity
}

// Each request after the first acknowledges application of the previous sample.
// Finish releases outstanding requests and supplies a complete final census.
type retentionProbe struct {
	requests chan retentionRequest
	finish   chan struct{}
	leader   ProcessIdentity
	foreign  ProcessIdentity
	signals  chan ProcessIdentity
}

func (p *retentionProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	p.leader = ProcessIdentity{PID: pid, Group: pid, Birth: "leader"}
	return p.leader, nil
}

func (p *retentionProbe) Census(ctx context.Context) ([]ProcessIdentity, error) {
	scope, _ := CensusScopeFromContext(ctx)
	r := retentionRequest{scope: scope, reply: make(chan []ProcessIdentity, 1)}
	select {
	case <-p.finish:
		return []ProcessIdentity{p.foreign}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case p.requests <- r:
	}
	select {
	case <-p.finish:
		return []ProcessIdentity{p.foreign}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case rows := <-r.reply:
		return rows, nil
	}
}

func (p *retentionProbe) SignalOwned(_ context.Context, id ProcessIdentity) error {
	p.signals <- id
	return errors.New("recording signal only")
}

func TestObservedRetirementPIDReuse(t *testing.T) {
	for _, absence := range []bool{true, false} {
		t.Run(map[bool]string{true: "complete_absence", false: "retained_mismatch"}[absence], func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
			defer cancel()
			input, commands := testPipe(t)
			output, stdout := testPipe(t)
			childInput, childRelease := testPipe(t)
			// The helper cannot exit until childRelease closes. The leader reports
			// its PID before waiting, then acknowledges that it has reaped it.
			cmd := exec.CommandContext(ctx, "/bin/sh", "-c", "cat <&3 >/dev/null & child=$!; printf '%s\\n' \"$child\"; read release; wait \"$child\"; printf 'reaped\\n'; read finish")
			cmd.Stdin, cmd.Stdout = input, stdout
			cmd.ExtraFiles = []*os.File{childInput}
			ConfigureCommand(cmd)
			probe := &retentionProbe{requests: make(chan retentionRequest), finish: make(chan struct{}), signals: make(chan ProcessIdentity, 16)}
			observer := &deadlineEvidenceObserver{}
			start := make(chan error, 1)
			go func() {
				start <- StartObserved(WithProcessIdentityProbe(WithProcessObserver(ctx, observer), probe), cmd)
			}()
			finished := false
			t.Cleanup(func() {
				if !finished {
					cancel()
					if err := <-start; err == nil {
						_ = WaitObserved(context.Background(), cmd)
					}
				}
			})
			if err := output.SetReadDeadline(time.Now().Add(15 * time.Second)); err != nil {
				t.Fatal(err)
			}
			reader := bufio.NewReader(output)
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			childPID, err := strconv.Atoi(strings.TrimSpace(line))
			if err != nil || childPID <= 1 {
				t.Fatalf("helper pid %q: %v", line, err)
			}
			next := func() retentionRequest {
				t.Helper()
				select {
				case r := <-probe.requests:
					return r
				case <-ctx.Done():
					t.Fatal("census barrier:", ctx.Err())
					return retentionRequest{}
				}
			}
			r := next()
			child := ProcessIdentity{PID: childPID, ParentPID: probe.leader.PID, Group: childPID, Birth: "child"}
			probe.foreign = ProcessIdentity{PID: childPID, ParentPID: 1, Group: childPID, Birth: "unrelated-replacement"}
			r.reply <- []ProcessIdentity{probe.leader, child}
			if err := <-start; err != nil {
				finished = true
				t.Fatal(err)
			}
			// Leave a success value for failure cleanup, which owns WaitObserved.
			start <- nil
			r = next()
			found := false
			for _, id := range r.scope.Owned {
				found = found || id.PID == childPID && id.Birth == child.Birth
			}
			if !found {
				t.Fatal("positive control: child was never retained")
			}
			_ = childRelease.Close()
			if _, err := fmt.Fprintln(commands, "release"); err != nil {
				t.Fatal(err)
			}
			if line, err := reader.ReadString('\n'); err != nil || line != "reaped\n" {
				t.Fatalf("helper reap barrier: %q %v", line, err)
			}
			if absence {
				r.reply <- []ProcessIdentity{probe.leader}
				r = next()
			}
			r.reply <- []ProcessIdentity{probe.leader, probe.foreign, {PID: childPID + 1000000, ParentPID: childPID, Group: childPID + 1000000, Birth: "foreign-child"}}
			r = next() // Prior mismatch/discovery decision is now applied.
			// The finish view omits the leader and is valid only after join.
			// Stop periodic requests before exposing it to the cleanup census.
			value, _ := observedCommands.Load(cmd)
			tracked := value.(*observedCommand)
			tracked.stop()
			<-tracked.done
			close(probe.finish)
			if _, err := fmt.Fprintln(commands, "finish"); err != nil {
				t.Fatal(err)
			}
			err = WaitObserved(ctx, cmd)
			finished = true
			evidence := observer.evidence
			if len(probe.signals) != 0 {
				t.Fatalf("replacement signalled: %+v", <-probe.signals)
			}
			if absence {
				if err != nil || !evidence.Joined || !evidence.DrainKnown {
					t.Fatalf("proven-absent descendant poisoned drain: err=%v evidence=%+v", err, evidence)
				}
				if len(r.scope.Owned) != 1 || len(evidence.Owned) != 1 || evidence.Owned[0] != evidence.Leader {
					t.Fatalf("residual roster retained history: scope=%+v evidence=%+v", r.scope.Owned, evidence)
				}
			} else {
				if err == nil || evidence.DrainKnown || !strings.Contains(evidence.Reason, "retained_birth_mismatch") {
					t.Fatalf("still-retained mismatch recovered: err=%v evidence=%+v", err, evidence)
				}
				if len(r.scope.Owned) != 2 {
					t.Fatalf("mismatch adopted foreign child or lost original: %+v", r.scope.Owned)
				}
			}
			t.Logf("absence=%v joined=%v drain_known=%v reason=%q", absence, evidence.Joined, evidence.DrainKnown, evidence.Reason)
		})
	}
}

func TestRetirementBoundedChurn(t *testing.T) {
	for _, recycle := range []bool{false, true} {
		t.Run(fmt.Sprintf("recycled=%v", recycle), func(t *testing.T) {
			probe := &descendantProbe{}
			tracked := descendantTracker(probe)
			survivor := ProcessIdentity{PID: 4500, ParentPID: tracked.leader.PID, Group: 4500, Birth: "survivor"}
			probe.rows = []ProcessIdentity{tracked.leader, survivor}
			if _, err := tracked.sample(t.Context()); err != nil {
				t.Fatal(err)
			}
			survivor.ParentPID = 1
			for wave := 0; wave < 10000; wave++ {
				probe.rows = []ProcessIdentity{survivor} // leader disappears; anchor must remain.
				base := 10000 + wave*4
				if recycle {
					base = 10000
				}
				for i := 0; i < 4; i++ {
					probe.rows = append(probe.rows, ProcessIdentity{PID: base + i, ParentPID: survivor.PID, Group: base + i, Birth: fmt.Sprintf("wave-%d", wave)})
				}
				if _, err := tracked.sample(t.Context()); err != nil {
					t.Fatal(err)
				}
				if len(tracked.owned) != 6 || tracked.unknown {
					t.Fatalf("wave %d: retained=%d want 6 unknown=%v", wave, len(tracked.owned), tracked.unknown)
				}
				probe.rows = []ProcessIdentity{survivor}
				if _, err := tracked.sample(t.Context()); err != nil {
					t.Fatal(err)
				}
				if got := len(tracked.ownedSnapshot()); got != 2 {
					t.Fatalf("wave %d: residual roster=%d want 2 (leader plus survivor)", wave, got)
				}
				probe.rows = append(probe.rows, ProcessIdentity{PID: base, ParentPID: 1, Group: base, Birth: "unrelated"})
				if _, err := tracked.sample(t.Context()); err != nil || tracked.unknown || len(tracked.owned) != 2 {
					t.Fatalf("wave %d: retired PID still confers ownership/conflict: err=%v retained=%d unknown=%v", wave, err, len(tracked.owned), tracked.unknown)
				}
			}
			grandchild := ProcessIdentity{PID: 60000, ParentPID: survivor.PID, Group: 60000, Birth: "grandchild"}
			probe.rows = []ProcessIdentity{survivor, grandchild}
			if _, err := tracked.sample(t.Context()); err != nil || len(tracked.owned) != 3 {
				t.Fatalf("survivor lost its chain: %v %+v", err, tracked.owned)
			}
			probe.rows = nil
			if evidence := tracked.drain(t.Context()); !evidence.DrainKnown || len(evidence.Owned) != 1 {
				t.Fatalf("final residual roster: %+v", evidence)
			}
			t.Log("10000 waves: retained <= 6; residual = leader + survivor; final roster = leader")
		})
	}
}

func TestRetirementRequiresAcceptedCompleteCensus(t *testing.T) {
	for _, kind := range []string{"partial-error", "outage", "cancelled", "late-return"} {
		t.Run(kind, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			entered, release, returned := make(chan struct{}), make(chan struct{}), make(chan struct{})
			probe := uncertainLaunchProbe{census: func(context.Context) ([]ProcessIdentity, error) {
				close(entered)
				switch kind {
				case "partial-error":
					return nil, errors.New("partial snapshot")
				case "outage":
					return nil, &CensusSnapshotUnavailableError{Err: syscall.EIO}
				case "cancelled":
					cancel()
					return nil, nil
				default:
					<-release
					close(returned)
					return nil, nil
				}
			}}
			tracked := descendantTracker(probe)
			child := ProcessIdentity{PID: 4200, ParentPID: tracked.leader.PID, Birth: "child"}
			tracked.owned[child.PID] = child
			if kind == "late-return" {
				go func() { <-entered; cancel() }()
			}
			_, err := tracked.sample(ctx)
			if kind == "late-return" {
				close(release)
				<-returned
			}
			if err == nil || tracked.owned[child.PID] != child {
				t.Fatalf("unaccepted sample retired obligation: err=%v owned=%+v", err, tracked.owned)
			}
		})
	}
}

func TestRetirementNeverClearsMismatch(t *testing.T) {
	probe := &descendantProbe{}
	tracked := descendantTracker(probe)
	child := ProcessIdentity{PID: 4200, ParentPID: tracked.leader.PID, Birth: "original"}
	tracked.owned[child.PID] = child
	probe.rows = []ProcessIdentity{{PID: child.PID, ParentPID: 1, Group: 4200, Birth: "replacement"}}
	if _, err := tracked.sample(t.Context()); err != nil || !tracked.unknown || tracked.owned[child.PID].Birth != "original" {
		t.Fatalf("present mismatch evicted or replaced: err=%v owned=%+v", err, tracked.owned)
	}
	probe.rows = nil
	evidence := tracked.drain(t.Context())
	if evidence.DrainKnown || !strings.Contains(evidence.Reason, "retained_birth_mismatch") {
		t.Fatalf("later absence cleared anomaly: %+v", evidence)
	}
	if len(evidence.Owned) != 1 {
		t.Fatalf("resolved obligation retained despite separate sticky anomaly: %+v", evidence)
	}
}

func TestRetirementPreservesIndependentRoots(t *testing.T) {
	probe := &descendantProbe{}
	tracked := descendantTracker(probe)
	parent := ProcessIdentity{PID: 4200, ParentPID: tracked.leader.PID, Group: 4200, Birth: "parent"}
	child := ProcessIdentity{PID: 4300, ParentPID: parent.PID, Group: 4300, Birth: "child"}
	probe.rows = []ProcessIdentity{tracked.leader, parent, child}
	if _, err := tracked.sample(t.Context()); err != nil {
		t.Fatal(err)
	}
	child.ParentPID = 1
	grandchild := ProcessIdentity{PID: 4400, ParentPID: child.PID, Group: 4400, Birth: "grandchild"}
	probe.rows = []ProcessIdentity{child, grandchild}
	if _, err := tracked.sample(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(tracked.owned) != 3 || tracked.owned[child.PID].Birth != child.Birth || tracked.owned[grandchild.PID].Birth != grandchild.Birth || tracked.unknown {
		t.Fatalf("retiring parent lost independent child chain: %+v", tracked.owned)
	}
	child.Zombie = true
	probe.rows = []ProcessIdentity{child}
	if _, err := tracked.sample(t.Context()); err != nil || len(tracked.owned) != 2 {
		t.Fatalf("zombie retired before absence: %v %+v", err, tracked.owned)
	}
	probe.rows = nil
	if _, err := tracked.sample(t.Context()); err != nil || len(tracked.owned) != 1 {
		t.Fatalf("zombie not retired on absence: %v %+v", err, tracked.owned)
	}
}

func TestRetirementPopulationPeak(t *testing.T) {
	probe := &descendantProbe{}
	tracked := descendantTracker(probe)
	probe.rows = []ProcessIdentity{tracked.leader}
	for i := 0; i < 4096; i++ {
		probe.rows = append(probe.rows, ProcessIdentity{PID: 10000 + i, ParentPID: tracked.leader.PID, Group: 10000 + i, Birth: "peak-child"})
	}
	if _, err := tracked.sample(t.Context()); err != nil || len(tracked.owned) != 4097 {
		t.Fatalf("population peak not captured: err=%v retained=%d", err, len(tracked.owned))
	}
	probe.rows = nil
	if _, err := tracked.sample(t.Context()); err != nil || len(tracked.owned) != 1 {
		t.Fatalf("population peak retained after absence: err=%v retained=%d", err, len(tracked.owned))
	}
}

func TestRetirementDoesNotRecoverEvidenceHistory(t *testing.T) {
	for _, outage := range []bool{true, false} {
		t.Run(fmt.Sprintf("classified_outage=%v", outage), func(t *testing.T) {
			var sampleErr error
			var rows []ProcessIdentity
			probe := uncertainLaunchProbe{census: func(context.Context) ([]ProcessIdentity, error) { return rows, sampleErr }}
			tracked := descendantTracker(probe)
			tracked.owned[4200] = ProcessIdentity{PID: 4200, Birth: "child"}
			sampleErr = errors.New("unverifiable row")
			if outage {
				sampleErr = &CensusSnapshotUnavailableError{Err: syscall.EIO}
			}
			_, err := tracked.sample(t.Context())
			tracked.recordSampleFailure("periodic_sample", err)
			if len(tracked.owned) != 2 {
				t.Fatal("failed census retired child")
			}
			sampleErr = nil
			if _, err := tracked.sample(t.Context()); err != nil || len(tracked.owned) != 1 || tracked.outages != map[bool]uint64{true: 1, false: 0}[outage] || tracked.unknown == outage {
				t.Fatalf("absence altered evidence history: err=%v retained=%d outages=%d unknown=%v", err, len(tracked.owned), tracked.outages, tracked.unknown)
			}
			evidence := tracked.drain(t.Context())
			if evidence.DrainKnown != outage || outage && (!strings.Contains(evidence.Reason, "process census recovered") || !strings.Contains(evidence.Reason, "outages=1")) {
				t.Fatalf("post-join recovery policy changed: %+v", evidence)
			}
		})
	}
}
