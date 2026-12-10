// Package observefake detects metadata subprocesses consuming a run's launch.
package observefake

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

// Observer records callbacks and refuses BeforeStart before any host census.
type Observer struct {
	before, started, finished, probes atomic.Int32
}

// WithContext installs both the recording observer and its identity probe.
func WithContext(ctx context.Context) (context.Context, *Observer) {
	o := &Observer{}
	return execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, o), identityProbe{o}), o
}

func (o *Observer) BeforeStart(context.Context, string) error {
	o.before.Add(1)
	return errors.New("metadata must not consume the engine observation")
}
func (o *Observer) Started(context.Context, execproc.ProcessIdentity) error {
	o.started.Add(1)
	return nil
}
func (o *Observer) Finished(context.Context, execproc.ProcessEvidence) error {
	o.finished.Add(1)
	return nil
}

// AssertUnused checks every observer callback and identity-probe method.
func (o *Observer) AssertUnused(t testing.TB) {
	t.Helper()
	if o.before.Load() != 0 || o.started.Load() != 0 || o.finished.Load() != 0 || o.probes.Load() != 0 {
		t.Fatalf("metadata consumed launch observation: before=%d started=%d finished=%d probe=%d", o.before.Load(), o.started.Load(), o.finished.Load(), o.probes.Load())
	}
}

type identityProbe struct{ observer *Observer }

func (p identityProbe) Capture(context.Context, int) (execproc.ProcessIdentity, error) {
	p.observer.probes.Add(1)
	return execproc.ProcessIdentity{}, errors.New("unexpected metadata capture")
}
func (p identityProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	p.observer.probes.Add(1)
	return nil, errors.New("unexpected metadata census")
}
