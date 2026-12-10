//go:build linux || darwin

package execproc

import (
	"context"
	"errors"
	"os/exec"
	"testing"
	"time"
)

// activityStoreGate models the ad hoc durable store: one writer at a time.
// Accepted workspace activity writes and the process-evidence record share this
// serialization point (the ad hoc effect gate plus the single SQLite writer).
type activityStoreGate struct {
	token chan struct{}
}

func newActivityStoreGate() *activityStoreGate {
	g := &activityStoreGate{token: make(chan struct{}, 1)}
	g.token <- struct{}{}
	return g
}

func (g *activityStoreGate) acquire(ctx context.Context) error {
	select {
	case <-g.token:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (g *activityStoreGate) release() { g.token <- struct{}{} }

// contendedPersistObserver reproduces the ad hoc durable observer: its Finished
// record is a store write that queues behind accepted workspace activity writes
// on the shared gate. It is only slow because it waits, not because it computes.
type contendedPersistObserver struct {
	gate      *activityStoreGate
	persisted bool
	ctxErr    error
	evidence  ProcessEvidence
}

func (*contendedPersistObserver) BeforeStart(context.Context, string) error      { return nil }
func (*contendedPersistObserver) Started(context.Context, ProcessIdentity) error { return nil }
func (o *contendedPersistObserver) Finished(ctx context.Context, e ProcessEvidence) error {
	o.evidence = e
	if err := o.gate.acquire(ctx); err != nil {
		o.ctxErr = err
		return err
	}
	defer o.gate.release()
	o.persisted = true
	return nil
}

// emptyCensusProbe proves drain immediately without a host dependency.
type emptyCensusProbe struct{}

func (*emptyCensusProbe) Capture(context.Context, int) (ProcessIdentity, error) {
	return ProcessIdentity{}, errors.New("unused")
}
func (*emptyCensusProbe) Census(context.Context) ([]ProcessIdentity, error) { return nil, nil }

// TestDrainedEvidencePersistsThroughQueuedActivityWrites reproduces an ad hoc
// run whose workspace activity writes are serialized with the process-evidence
// record. The queued activity writes hold the store gate past the old evidence
// budget, so the drained record persisted late and the run ended
// PROCESS_EVIDENCE_PERSIST_FAILED even though drain was proven.
//
// The run event-session hypothesis is deliberately not tested here: the ad hoc
// durable Finished record never traverses a RunEventSession, and that session
// type lives above core/execproc, so this package cannot exercise it.
func TestDrainedEvidencePersistsThroughQueuedActivityWrites(t *testing.T) {
	cmd := exec.Command("/bin/sh", "-c", "exit 0")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	id := ProcessIdentity{PID: cmd.Process.Pid, Group: cmd.Process.Pid, Birth: "fixture-birth"}
	gate := newActivityStoreGate()
	observer := &contendedPersistObserver{gate: gate}
	done := make(chan struct{})
	close(done)
	tracked := &observedCommand{observer: observer, probe: &emptyCensusProbe{}, nonce: "fixture", leader: id, owned: map[int]ProcessIdentity{id.PID: id}, stop: func() {}, done: done}
	observedCommands.Store(cmd, tracked)

	writerHolds := make(chan struct{})
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		if err := gate.acquire(context.Background()); err != nil {
			return
		}
		defer gate.release()
		close(writerHolds)
		// Twelve accepted workspace activity writes, 200ms each, through
		// completion. They are serialized on the store gate as one pending batch.
		for i := 0; i < 12; i++ {
			time.Sleep(200 * time.Millisecond)
		}
	}()
	<-writerHolds

	err := WaitObserved(t.Context(), cmd)
	if err != nil {
		t.Fatalf("drained evidence persist failed under queued activity writes: %v", err)
	}
	if !observer.persisted {
		t.Fatalf("evidence record not persisted: ctx_err=%v", observer.ctxErr)
	}
	if !observer.evidence.Joined || !observer.evidence.DrainKnown {
		t.Fatalf("drain proof lost: %+v", observer.evidence)
	}
	<-writerDone
}
