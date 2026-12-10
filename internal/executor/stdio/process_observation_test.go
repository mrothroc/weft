//go:build darwin || linux

package stdio

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

type startupProof struct {
	ready                             <-chan struct{}
	cause, errorCensus, errorFinished error
	evidence                          execproc.ProcessEvidence
}

func (*startupProof) BeforeStart(context.Context, string) error               { return nil }
func (*startupProof) Started(context.Context, execproc.ProcessIdentity) error { return nil }
func (p *startupProof) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	p.evidence = e
	return p.errorFinished
}
func (p *startupProof) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	select {
	case <-p.ready:
		return execproc.ProcessIdentity{PID: pid, Group: pid, Birth: "fixture"}, p.cause
	case <-ctx.Done():
		return execproc.ProcessIdentity{}, ctx.Err()
	}
}
func (p *startupProof) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	return nil, p.errorCensus
}

func TestExecutePreCanceledSkipsGitAndRecordsNotStarted(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf started > engine-started\n")
	t.Setenv("PATH", t.TempDir())
	for _, cause := range []error{context.Canceled, context.DeadlineExceeded} {
		t.Run(cause.Error(), func(t *testing.T) {
			ctx := t.Context()
			var cancel context.CancelFunc
			if cause == context.Canceled {
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			} else {
				ctx, cancel = context.WithDeadline(ctx, time.Now().Add(-time.Second))
				defer cancel()
			}
			proof := &startupProof{}
			ctx = execproc.WithProcessObserver(ctx, proof)
			events, err := NewStdioExecutor(binary).Execute(ctx, dir, &executor.Quest{})
			var failure *execproc.StartFailureError
			if events != nil || !errors.Is(err, cause) || !errors.As(err, &failure) || !strings.Contains(err.Error(), cause.Error()) {
				t.Fatalf("expected pre-launch %v, got events=%v err=%v", cause, events, err)
			}
			if failure.Proof() == nil || !proof.evidence.NotStarted || !proof.evidence.DrainKnown {
				t.Fatalf("no acknowledged no-start proof: %+v", proof.evidence)
			}
			if _, err := os.Stat(filepath.Join(dir, "engine-started")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("pre-launch cancellation allowed a child effect: %v", err)
			}
		})
	}
}

func TestExecutePostStartObservationFailure(t *testing.T) {
	ready, source := executortest.ReadinessTimeout(t)
	marker := filepath.Join(t.TempDir(), "effects")
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nprintf x >> '"+marker+"'\n"+ready)
	proof := &startupProof{ready: source(0), cause: context.Canceled, errorCensus: errors.New("census failure"), errorFinished: errors.New("finished failure")}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx = execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, proof), proof)
	events, err := NewStdioExecutor(binary).Execute(ctx, t.TempDir(), &executor.Quest{Task: executor.TaskIdentity{ID: "item"}})
	var observation *execproc.ProcessObservationError
	if events != nil || !errors.As(err, &observation) {
		t.Errorf("synchronous observation lost: events=%v err=%v", events, err)
	}
	for _, cause := range []error{proof.cause, proof.errorCensus, proof.errorFinished} {
		if !errors.Is(err, cause) {
			t.Errorf("cause %v lost: %v", cause, err)
		}
	}
	data, e := os.ReadFile(marker)
	if e != nil || string(data) != "x" {
		t.Fatalf("child effects=%q err=%v", data, e)
	}
	if !proof.evidence.Joined || proof.evidence.DrainKnown || proof.evidence.NotStarted {
		t.Fatalf("false drain: %+v", proof.evidence)
	}
}
