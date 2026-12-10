//go:build darwin || linux

package execproc

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestObservedReapDeliveryCoalesced(t *testing.T) {
	f := newReapFixture(t, nil, true)
	entered, release, newest := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }) })
	f.sampler.mu.Lock()
	sub := f.sampler.subscribers[f.tracked]
	f.sampler.mu.Unlock()
	f.clock.afterFire = nil
	f.source.frames <- reapFrame{snapshot: coalescingSnapshotFunc(func(context.Context, ProcessCensusScope) ([]ProcessIdentity, error) {
		close(entered)
		<-release
		return []ProcessIdentity{f.tracked.leader}, nil
	})}
	f.clock.advance(5 * time.Millisecond)
	reapAwait(t, entered, "first projection not entered")
	f.frame(nil, nil) // Complete absence is superseded before this subscriber samples it.
	f.source.frames <- reapFrame{snapshot: coalescingSnapshotFunc(func(context.Context, ProcessCensusScope) ([]ProcessIdentity, error) {
		close(newest)
		return []ProcessIdentity{f.tracked.leader}, nil
	})}
	f.clock.advance(5 * time.Millisecond)
	once.Do(func() { close(release) })
	reapAwait(t, newest, "newest frame not projected")
	samplerWait(t, func() bool { return sub.pending.Load() == 0 })
	f.retained(t)
	f.noFinished(t)
	if f.subscribers() != 1 {
		t.Fatal("unprojected absence released subscriber")
	}
}

func TestObservedReapDeliveryStale(t *testing.T) {
	f := newReapFixture(t, nil, true)
	f.sampler.mu.Lock()
	sub := f.sampler.subscribers[f.tracked]
	f.sampler.mu.Unlock()
	last := uint64(2)
	called := false
	sub.apply(censusDelivery{sequence: 1, snapshot: coalescingSnapshotFunc(func(context.Context, ProcessCensusScope) ([]ProcessIdentity, error) { called = true; return nil, nil })}, &last)
	if called {
		t.Fatal("stale sequence was projected")
	}
	sub.apply(censusDelivery{sequence: 3, snapshot: coalescingSnapshotFunc(func(context.Context, ProcessCensusScope) ([]ProcessIdentity, error) { return nil, ErrCensusScopeStale })}, &last)
	f.retained(t)
	f.noFinished(t)
	if f.subscribers() != 1 {
		t.Fatal("stale delivery released subscriber")
	}
}

func TestObservedReapDeliveryCancelled(t *testing.T) {
	for _, phase := range []string{"acquisition", "projection"} {
		t.Run(phase, func(t *testing.T) {
			f := newReapFixture(t, nil, true)
			entered, release, returned, ticked := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			var once sync.Once
			t.Cleanup(func() { once.Do(func() { close(release) }) })
			f.clock.afterFire = nil
			snapshot := coalescingSnapshotFunc(func(context.Context, ProcessCensusScope) ([]ProcessIdentity, error) { return nil, nil })
			frame := reapFrame{snapshot: snapshot}
			if phase == "acquisition" {
				frame.entered = entered
				frame.release = release
			} else {
				frame.snapshot = coalescingSnapshotFunc(func(context.Context, ProcessCensusScope) ([]ProcessIdentity, error) {
					close(entered)
					<-release
					close(returned)
					return nil, nil
				})
			}
			f.source.frames <- frame
			go func() { f.clock.advance(5 * time.Millisecond); close(ticked) }()
			reapAwait(t, entered, "late result barrier not entered")
			f.cancel()
			reapAwait(t, f.tracked.done, "cancel did not stop subscriber")
			once.Do(func() { close(release) })
			reapAwait(t, ticked, "cancelled acquisition did not return")
			if phase == "projection" {
				reapAwait(t, returned, "cancelled projection did not return")
			}
			f.retained(t)
			f.noFinished(t)
			if f.subscribers() != 0 {
				t.Fatal("cancel retained subscriber")
			}
		})
	}
}
