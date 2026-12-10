//go:build darwin || linux

package execproc

import (
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

type descendantProbe struct {
	mu       sync.Mutex
	rows     []ProcessIdentity
	signals  []ProcessIdentity
	signal   func(context.Context, ProcessIdentity) error
	censuses int
}

func (*descendantProbe) Capture(context.Context, int) (ProcessIdentity, error) {
	return ProcessIdentity{}, errors.New("unused capture")
}
func (p *descendantProbe) Census(context.Context) ([]ProcessIdentity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.censuses++
	return append([]ProcessIdentity(nil), p.rows...), nil
}
func (p *descendantProbe) SignalOwned(ctx context.Context, id ProcessIdentity) error {
	p.mu.Lock()
	p.signals = append(p.signals, id)
	p.mu.Unlock()
	if p.signal != nil {
		return p.signal(ctx, id)
	}
	return errors.New("injected signal refusal")
}

func descendantTracker(p ProcessIdentityProbe) *observedCommand {
	leader := ProcessIdentity{PID: 4100, Group: 4100, Birth: "leader"}
	return &observedCommand{probe: p, leader: leader, nonce: "fixture", owned: map[int]ProcessIdentity{leader.PID: leader}}
}

func TestCensusForeignProcessNotOwned(t *testing.T) {
	for _, group := range []int{4100, 4300} {
		p := &descendantProbe{}
		tracked := descendantTracker(p)
		child := ProcessIdentity{PID: 4200, ParentPID: 4100, Group: 4200, Birth: "child"}
		foreign := ProcessIdentity{PID: 4300, ParentPID: 1, Group: group, Birth: "foreign"}
		p.rows = []ProcessIdentity{foreign, child, tracked.leader}
		if _, err := tracked.sample(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, ok := tracked.owned[foreign.PID]; ok {
			t.Fatalf("foreign process adopted solely by group: %+v", foreign)
		}
		if _, ok := tracked.owned[child.PID]; !ok {
			t.Fatal("positive control: traceable child not owned")
		}
	}
}

func TestCensusLeaderGroupJoinBoundary(t *testing.T) {
	child := ProcessIdentity{PID: 4200, ParentPID: 1, Group: 4100, Birth: "orphan"}
	for _, beforeJoin := range []bool{true, false} {
		p := &descendantProbe{rows: []ProcessIdentity{child}}
		tracked := descendantTracker(p)
		tracked.pinnedLeader = beforeJoin
		if _, err := tracked.sample(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, adopted := tracked.owned[child.PID]
		if adopted != beforeJoin {
			t.Fatalf("leader group adoption beforeJoin=%v: owned=%v", beforeJoin, tracked.owned)
		}
		_, live, unknown := tracked.liveProcesses(p.rows)
		if len(live) != 1 || unknown {
			t.Fatalf("leader-group survivor did not obstruct drain: live=%v unknown=%v", live, unknown)
		}
	}
}

func TestCensusJoiningRequiresCurrentLeader(t *testing.T) {
	child := ProcessIdentity{PID: 4200, ParentPID: 1, Group: 4100, Birth: "orphan"}
	for _, present := range []bool{false, true} {
		p := &descendantProbe{rows: []ProcessIdentity{child}}
		tracked := descendantTracker(p)
		tracked.pinnedLeader, tracked.joining = true, true
		if present {
			p.rows = append(p.rows, tracked.leader)
		}
		if _, err := tracked.sample(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, adopted := tracked.owned[child.PID]
		if adopted != present {
			t.Fatalf("joining group authority present=%v: owned=%v", present, tracked.owned)
		}
	}
}

func TestCensusMissedDetachedReparentedLimit(t *testing.T) {
	foreign := ProcessIdentity{PID: 4300, ParentPID: 1, Group: 4300, Birth: "untraceable"}
	p := &descendantProbe{rows: []ProcessIdentity{foreign}}
	evidence, err := waitDescendantFixture(t, p, nil)
	if err != nil || !evidence.DrainKnown || len(p.signals) != 0 {
		t.Fatalf("undetected escape limit changed: err=%v evidence=%+v signals=%v", err, evidence, p.signals)
	}
	for _, id := range evidence.Owned {
		if id.PID == foreign.PID {
			t.Fatal("untraceable process adopted")
		}
	}
}

func TestCensusDescendantOwnership(t *testing.T) {
	t.Run("new group and retained reparented root", func(t *testing.T) {
		p := &descendantProbe{}
		tracked := descendantTracker(p)
		child := ProcessIdentity{PID: 4200, ParentPID: 4100, Group: 4200, Birth: "child"}
		p.rows = []ProcessIdentity{child, tracked.leader}
		if _, err := tracked.sample(t.Context()); err != nil {
			t.Fatal(err)
		}
		if tracked.unknown {
			t.Fatal("traceable new-group child poisoned evidence")
		}
		child.ParentPID = 1
		grandchild := ProcessIdentity{PID: 4400, ParentPID: 4200, Group: 4400, Birth: "grandchild"}
		p.rows = []ProcessIdentity{grandchild, child}
		if _, err := tracked.sample(t.Context()); err != nil {
			t.Fatal(err)
		}
		if tracked.unknown || len(tracked.owned) != 3 {
			t.Fatalf("retained parent chain lost: %+v", tracked.owned)
		}
	})
	t.Run("birth conflict outside initial group", func(t *testing.T) {
		p := &descendantProbe{}
		tracked := descendantTracker(p)
		tracked.owned[4200] = ProcessIdentity{PID: 4200, Birth: "old", Group: 4200}
		p.rows = []ProcessIdentity{{PID: 4200, ParentPID: 1, Group: 4200, Birth: "replacement"}}
		p.rows = append(p.rows, ProcessIdentity{PID: 4400, ParentPID: 4200, Group: 4400, Birth: "foreign-child"})
		if _, err := tracked.sample(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !tracked.unknown || tracked.owned[4200].Birth != "old" {
			t.Fatal("birth conflict did not retain uncertainty and original identity")
		}
		if _, adopted := tracked.owned[4400]; adopted {
			t.Fatal("reused parent PID adopted foreign child")
		}
	})
	t.Run("missing birth", func(t *testing.T) {
		p := &descendantProbe{}
		tracked := descendantTracker(p)
		p.rows = []ProcessIdentity{tracked.leader, {PID: 4200, ParentPID: 4100, Group: 4200}}
		if _, err := tracked.sample(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, ok := tracked.owned[4200]; ok {
			t.Fatal("identity without birth adopted")
		}
		if !tracked.unknown {
			t.Fatal("unverifiable child did not poison evidence")
		}
	})
}

func waitDescendantFixture(t *testing.T, probe ProcessIdentityProbe, children []ProcessIdentity) (ProcessEvidence, error) {
	t.Helper()
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	observer := &deadlineEvidenceObserver{}
	tracked := descendantTracker(probe)
	for _, child := range children {
		tracked.owned[child.PID] = child
	}
	tracked.observer = observer
	tracked.stop = func() {}
	tracked.done = make(chan struct{})
	close(tracked.done)
	observedCommands.Store(cmd, tracked)
	err := WaitObserved(t.Context(), cmd)
	return observer.evidence, err
}

func TestWaitObservedSignalsDescendantByIdentity(t *testing.T) {
	child := ProcessIdentity{PID: 4200, ParentPID: 1, Group: 4200, Birth: "child"}
	p := &descendantProbe{rows: []ProcessIdentity{child}}
	p.signal = func(_ context.Context, id ProcessIdentity) error {
		if id.PID != child.PID || id.Birth != child.Birth {
			t.Errorf("wrong signal identity: %+v", id)
		}
		p.mu.Lock()
		p.rows = nil
		p.mu.Unlock()
		return nil
	}
	evidence, err := waitDescendantFixture(t, p, []ProcessIdentity{child})
	if err != nil || !evidence.DrainKnown {
		t.Fatalf("identity cleanup did not drain: %v %+v", err, evidence)
	}
	if len(p.signals) != 1 || p.censuses < 2 {
		t.Fatalf("signal was not followed by census: signals=%v censuses=%d", p.signals, p.censuses)
	}
}

func TestWaitObservedDescendantSurvivorBudget(t *testing.T) {
	child := ProcessIdentity{PID: 4200, ParentPID: 1, Group: 4200, Birth: "child"}
	for _, blocking := range []bool{false, true} {
		p := &descendantProbe{rows: []ProcessIdentity{child}}
		release := make(chan struct{})
		if blocking {
			p.signal = func(context.Context, ProcessIdentity) error { <-release; return errors.New("late refusal") }
		}
		started := time.Now()
		evidence, err := waitDescendantFixture(t, p, []ProcessIdentity{child})
		close(release)
		if elapsed := time.Since(started); elapsed > processCleanupBudget+2*time.Second {
			t.Fatalf("cleanup budget multiplied: %v", elapsed)
		}
		if err == nil || evidence.DrainKnown || !strings.Contains(evidence.Reason, "pid 4200") || !strings.Contains(evidence.Reason, "child") {
			t.Fatalf("survivor identity missing: %v %+v", err, evidence)
		}
		p.mu.Lock()
		count := len(p.signals)
		p.mu.Unlock()
		if count != 1 {
			t.Fatalf("wanted one bounded signal attempt, got %d", count)
		}
	}
}

type censusOnlyDescendants struct{ probe *descendantProbe }

func (p censusOnlyDescendants) Capture(ctx context.Context, pid int) (ProcessIdentity, error) {
	return p.probe.Capture(ctx, pid)
}
func (p censusOnlyDescendants) Census(ctx context.Context) ([]ProcessIdentity, error) {
	return p.probe.Census(ctx)
}

func TestWaitObservedMissingSignalCapability(t *testing.T) {
	child := ProcessIdentity{PID: 4200, ParentPID: 1, Group: 4200, Birth: "child"}
	p := &descendantProbe{rows: []ProcessIdentity{child}}
	evidence, err := waitDescendantFixture(t, censusOnlyDescendants{p}, []ProcessIdentity{child})
	if err == nil || evidence.DrainKnown || len(p.signals) != 0 || !strings.HasPrefix(evidence.Reason, "owned process remains after join") {
		t.Fatalf("unsupported signal lost survivor: err=%v evidence=%+v", err, evidence)
	}
}

func TestWaitObservedCleanupBudgetShared(t *testing.T) {
	p := &descendantProbe{}
	for pid := 4200; pid < 4220; pid++ {
		p.rows = append(p.rows, ProcessIdentity{PID: pid, ParentPID: 1, Group: pid, Birth: "child"})
	}
	p.signal = func(ctx context.Context, _ ProcessIdentity) error { <-ctx.Done(); return ctx.Err() }
	started := time.Now()
	evidence, err := waitDescendantFixture(t, p, append([]ProcessIdentity(nil), p.rows...))
	if time.Since(started) > processCleanupBudget+2*time.Second || err == nil || evidence.DrainKnown || !strings.Contains(evidence.Reason, "pid 4219") {
		t.Fatalf("shared cleanup budget failed: err=%v evidence=%+v", err, evidence)
	}
	p.mu.Lock()
	count := len(p.signals)
	p.mu.Unlock()
	if count != 1 {
		t.Fatalf("deadline allowed further signal requests: %d", count)
	}
}
