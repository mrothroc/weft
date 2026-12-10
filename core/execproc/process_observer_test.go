//go:build linux || darwin

package execproc

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

// fixtureProbe tests core evidence interpretation only. Real OS census and
// PID birth integration are verified by host tests using procidentity.
type fixtureProbe struct {
	ctx    context.Context
	mu     sync.Mutex
	leader ProcessIdentity
}

func (p *fixtureProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.leader = ProcessIdentity{PID: pid, Group: pid, Birth: "fixture-birth"}
	return p.leader, nil
}
func (p *fixtureProbe) Census(context.Context) ([]ProcessIdentity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ctx.Err() != nil {
		return nil, nil
	}
	return []ProcessIdentity{p.leader, {PID: p.leader.PID + 1, ParentPID: p.leader.PID, Group: p.leader.Group, Birth: "fixture-child"}}, nil
}
func fixtureProcessContext(ctx context.Context, observer ProcessObserver) context.Context {
	return WithProcessIdentityProbe(WithProcessObserver(ctx, observer), &fixtureProbe{ctx: ctx})
}

type evidenceObserver struct {
	mu         sync.Mutex
	started    chan ProcessIdentity
	evidence   ProcessEvidence
	failStart  bool
	failBefore bool
}

func (o *evidenceObserver) BeforeStart(context.Context, string) error {
	if o.failBefore {
		return errors.New("fixture launch refusal")
	}
	return nil
}
func (o *evidenceObserver) Started(_ context.Context, id ProcessIdentity) error {
	o.started <- id
	if o.failStart {
		return errors.New("fixture identity persistence failure")
	}
	return nil
}
func (o *evidenceObserver) Finished(_ context.Context, e ProcessEvidence) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.evidence = e
	return nil
}
func TestObservedProcessJoinsOwnedTree(t *testing.T) {
	observer := &evidenceObserver{started: make(chan ProcessIdentity, 1)}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	probe := &fixtureProbe{ctx: ctx}
	result := make(chan Result, 1)
	go func() {
		result <- Run(WithProcessIdentityProbe(WithProcessObserver(ctx, observer), probe), Spec{Binary: "/bin/sh", Args: []string{"-c", "sleep 30 & wait"}, WaitDelay: time.Second})
	}()
	var id ProcessIdentity
	select {
	case id = <-observer.started:
	case <-time.After(3 * time.Second):
		cancel()
		<-result
		t.Fatal("execution did not record owned launch identity")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		census, err := probe.Census(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		members := 0
		for _, p := range census {
			if p.Group == id.Group && !p.Zombie {
				members++
			}
		}
		if members >= 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("no live child positive control")
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	got := <-result
	if got.Class != Cancelled {
		t.Fatalf("cancel classification=%v error=%v", got.Class, got.Err)
	}
	observer.mu.Lock()
	evidence := observer.evidence
	observer.mu.Unlock()
	if !evidence.Joined || !evidence.DrainKnown || evidence.Leader.Birth == "" {
		t.Fatalf("no owned drain proof: %+v", evidence)
	}
	census, err := probe.Census(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range census {
		if p.Group == id.Group && !p.Zombie {
			t.Fatal("independent census sees surviving owned child")
		}
	}
}
func TestObservedLaunchPersistenceFailureRetainsUnknown(t *testing.T) {
	observer := &evidenceObserver{started: make(chan ProcessIdentity, 1), failStart: true}
	got := Run(fixtureProcessContext(t.Context(), observer), Spec{Binary: "/bin/sh", Args: []string{"-c", "sleep 30"}, WaitDelay: time.Second})
	if got.Class != StartError {
		t.Fatal("identity failure did not refuse execution")
	}
	var observation *ProcessObservationError
	if !errors.As(got.Err, &observation) || observation.Evidence == nil {
		t.Errorf("StartError lost typed post-start evidence: %v", got.Err)
	}
	if observer.evidence.DrainKnown || !observer.evidence.Joined {
		t.Fatal("unknown launch falsely marked drained")
	}
}
func TestObservedBeforeStartRefusalRunsNoProcess(t *testing.T) {
	observer := &evidenceObserver{started: make(chan ProcessIdentity, 1), failBefore: true}
	got := Run(fixtureProcessContext(t.Context(), observer), Spec{Binary: "/bin/sh", Args: []string{"-c", "exit 0"}})
	if got.Class != StartError || len(observer.started) != 0 {
		t.Fatal("launch refusal crossed spawn boundary")
	}
}

func TestObservedExecutionRequiresHostProbe(t *testing.T) {
	observer := &evidenceObserver{started: make(chan ProcessIdentity, 1)}
	got := Run(WithProcessObserver(t.Context(), observer), Spec{Binary: "/bin/sh", Args: []string{"-c", "exit 0"}})
	if got.Class != StartError || len(observer.started) != 0 {
		t.Fatal("missing probe crossed spawn boundary")
	}
}
