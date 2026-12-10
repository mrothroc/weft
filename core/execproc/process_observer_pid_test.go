//go:build linux || darwin

package execproc

import (
	"context"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

type fixedIdentityProbe struct{ id ProcessIdentity }

func (p fixedIdentityProbe) Capture(context.Context, int) (ProcessIdentity, error) {
	return p.id, nil
}
func (fixedIdentityProbe) Census(context.Context) ([]ProcessIdentity, error) { return nil, nil }

type launchRecordingObserver struct {
	mu       sync.Mutex
	started  bool
	finished bool
	evidence ProcessEvidence
}

func (*launchRecordingObserver) BeforeStart(context.Context, string) error { return nil }
func (o *launchRecordingObserver) Started(context.Context, ProcessIdentity) error {
	o.mu.Lock()
	o.started = true
	o.mu.Unlock()
	return nil
}
func (o *launchRecordingObserver) Finished(_ context.Context, e ProcessEvidence) error {
	o.mu.Lock()
	o.finished = true
	o.evidence = e
	o.mu.Unlock()
	return nil
}

// TestStartObservedRejectsUnusablePID proves a faulty probe returning pid 0 or 1
// is refused as an uncertain launch instead of being treated as an owned group.
func TestStartObservedRejectsUnusablePID(t *testing.T) {
	for _, pid := range []int{0, 1} {
		t.Run(fmt.Sprintf("pid_%d", pid), func(t *testing.T) {
			observer := &launchRecordingObserver{}
			ctx := WithProcessIdentityProbe(WithProcessObserver(context.Background(), observer), fixedIdentityProbe{id: ProcessIdentity{PID: pid, Group: pid, Birth: "fixed"}})
			cmd := exec.Command("/bin/sh", "-c", "sleep 30")
			err := StartObserved(ctx, cmd)
			if err == nil {
				t.Fatal("unusable pid accepted as an owned group")
			}
			observer.mu.Lock()
			started, finished, evidence := observer.started, observer.finished, observer.evidence
			observer.mu.Unlock()
			if started {
				t.Fatal("Started called for an unusable pid")
			}
			if !finished {
				t.Fatal("Finished not called for an uncertain launch")
			}
			if !strings.Contains(evidence.Reason, "launch identity uncertain") {
				t.Fatalf("uncertain-launch evidence missing: %+v", evidence)
			}
		})
	}
}
