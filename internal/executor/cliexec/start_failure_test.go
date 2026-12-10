//go:build linux || darwin

package cliexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

type startupPumpObserver struct {
	nonce                     string
	proof                     execproc.ProcessEvidence
	before, started, finished int
}

func (o *startupPumpObserver) BeforeStart(_ context.Context, nonce string) error {
	o.nonce = nonce
	o.before++
	return nil
}
func (o *startupPumpObserver) Started(context.Context, execproc.ProcessIdentity) error {
	o.started++
	return nil
}
func (o *startupPumpObserver) Finished(_ context.Context, e execproc.ProcessEvidence) error {
	o.finished++
	o.proof = e
	return nil
}

type startupPumpCollector struct {
	observer *startupPumpObserver
	cancel   context.CancelFunc
	failures []error
}

func (c *startupPumpCollector) Register(ctx context.Context, nonce string) error {
	if ctx.Err() != nil || c.observer.before != 1 || c.observer.nonce != nonce {
		return errors.New("launch not durably acknowledged before cancellation")
	}
	if c.cancel != nil {
		c.cancel()
	}
	return nil
}
func (*startupPumpCollector) Finished(context.Context, execproc.ProcessEvidence) error { return nil }
func (c *startupPumpCollector) ProcessFailure(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.failures = append(c.failures, err)
	return nil
}

func TestCLIStartFailureCancelledPumpKeepsTrustedCause(t *testing.T) {
	parent := t.Context()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	dir := t.TempDir()
	binary := filepath.Join(dir, "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nexit 99\n")
	o := &startupPumpObserver{}
	c := &startupPumpCollector{observer: o, cancel: cancel}
	ctx = execproc.WithProcessEvidenceCollector(execproc.WithProcessObserver(ctx, o), c)
	cli := &CLIExecutor{Binary: binary, AdapterKind: "fixture", Stdin: true, Verbosity: executor.VerbosityQuiet, Timeout: executortest.Timeout()}
	events, err := cli.Execute(ctx, dir, &iexecutor.Quest{})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan []iexecutor.Event, 1)
	go func() {
		var got []iexecutor.Event
		for event := range events {
			got = append(got, event)
		}
		done <- got
	}()
	var got []iexecutor.Event
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("CLI pump did not join")
	}
	if parent.Err() != nil || ctx.Err() != context.Canceled || o.before != 1 || o.started != 0 || o.finished != 1 || !o.proof.NotStarted || !o.proof.DrainKnown || len(got) != 0 {
		t.Fatalf("wrong launch-local cancellation boundary: before=%d started=%d finished=%d proof=%+v events=%d parent=%v", o.before, o.started, o.finished, o.proof, len(got), parent.Err())
	}
	if len(c.failures) != 1 {
		t.Fatalf("cancelled CLI pump lost trusted start failure: carrier calls=%d, want 1", len(c.failures))
	}
	var failure *execproc.StartFailureError
	if !errors.As(c.failures[0], &failure) || !errors.Is(c.failures[0], context.Canceled) || failure.Evidence == nil || failure.Evidence.Nonce != o.nonce {
		t.Fatalf("CLI carrier lost frozen cause/proof: %v", c.failures[0])
	}
}

func TestCLIStartFailureEventPreservesCause(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nexit 99\n")
	if err := os.Remove(binary); err != nil {
		t.Fatal(err)
	}
	o := &startupPumpObserver{}
	ctx := execproc.WithProcessObserver(t.Context(), o)
	cli := &CLIExecutor{Binary: binary, AdapterKind: "fixture", Stdin: true, Verbosity: executor.VerbosityQuiet, Timeout: executortest.Timeout()}
	events, err := cli.Execute(ctx, dir, &iexecutor.Quest{})
	if err != nil {
		t.Fatal(err)
	}
	var got []iexecutor.Event
	for event := range events {
		got = append(got, event)
	}
	if o.before != 1 || o.finished != 1 || o.started != 0 || !o.proof.NotStarted || !o.proof.DrainKnown || len(got) != 1 {
		t.Fatalf("wrong failed-Start fixture: observer=%+v events=%v", o, got)
	}
	failed, ok := got[0].(iexecutor.FailedEvent)
	var failure *execproc.StartFailureError
	if !ok || !errors.As(failed.Err, &failure) || !errors.Is(failed.Err, os.ErrNotExist) {
		t.Fatalf("CLI StartError event lost typed cause: Err=%T %v", failed.Err, failed.Err)
	}
}
