//go:build linux || darwin

package execproc

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
)

type finishFactsObserver struct {
	facts    ProcessFinishFacts
	present  bool
	calls    int
	evidence ProcessEvidence
}

func (*finishFactsObserver) BeforeStart(context.Context, string) error      { return nil }
func (*finishFactsObserver) Started(context.Context, ProcessIdentity) error { return nil }
func (o *finishFactsObserver) Finished(ctx context.Context, e ProcessEvidence) error {
	o.calls++
	o.facts, o.present = ProcessFinishFactsFromContext(ctx)
	o.evidence = e
	return nil
}

type finishFactsProbe struct {
	mu    sync.Mutex
	first error
}

func (*finishFactsProbe) Capture(_ context.Context, pid int) (ProcessIdentity, error) {
	return ProcessIdentity{PID: pid, Group: pid, Birth: "birth"}, nil
}
func (p *finishFactsProbe) Census(context.Context) ([]ProcessIdentity, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	err := p.first
	p.first = nil
	return nil, err
}

func TestProcessFinishFactsDeliveredAtFinished(t *testing.T) {
	for _, tc := range []struct {
		name, class string
		first       error
		count       uint64
	}{
		{"clean", "none", nil, 0},
		{"outage", "snapshot_unavailable", &CensusSnapshotUnavailableError{Err: syscall.EIO}, 1},
		{"sticky", "sticky", errors.New("unreadable census row"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observer := &finishFactsObserver{}
			ctx := WithProcessObserver(WithProcessIdentityProbe(t.Context(), &finishFactsProbe{first: tc.first}), observer)
			_ = Run(ctx, Spec{Binary: "/bin/sh", Args: []string{"-c", "exit 0"}})
			if observer.calls != 1 || !observer.present || observer.facts.Uncertainty != tc.class || observer.facts.OutageCount != tc.count {
				t.Fatalf("final facts calls=%d present=%v facts=%+v", observer.calls, observer.present, observer.facts)
			}
			if !observer.evidence.Joined {
				t.Fatal("Finished lost child join")
			}
		})
	}
	if _, ok := ProcessFinishFactsFromContext(t.Context()); ok {
		t.Fatal("absent facts inferred from ambient context")
	}
}

func TestProcessFinishFactsNotStarted(t *testing.T) {
	observer := &finishFactsObserver{}
	ctx := WithProcessObserver(WithProcessIdentityProbe(t.Context(), &finishFactsProbe{}), observer)
	_ = Run(ctx, Spec{Binary: filepath.Join(t.TempDir(), "missing-engine")})
	if observer.calls != 1 || !observer.evidence.NotStarted || !observer.present || observer.facts != (ProcessFinishFacts{Uncertainty: "none"}) {
		t.Fatalf("NotStarted facts calls=%d present=%v facts=%+v", observer.calls, observer.present, observer.facts)
	}
}
