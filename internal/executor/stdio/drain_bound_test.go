//go:build darwin || linux

package stdio

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/procidentity"
)

func TestStdioStderrHeldByDescendantIsBounded(t *testing.T) {
	dir := t.TempDir()
	fifo := filepath.Join(dir, "release")
	if err := syscall.Mkfifo(fifo, 0600); err != nil {
		t.Fatal(err)
	}
	// Opening both ends lets the leader open its read descriptor before
	// starting the holder. Closing our descriptor then supplies EOF even
	// if the holder has yet to be scheduled.
	writer, err := os.OpenFile(fifo, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	releaseHolder := sync.OnceFunc(func() {
		if err := writer.Close(); err != nil {
			t.Errorf("release stderr holder: %v", err)
		}
	})
	t.Cleanup(releaseHolder)

	binary := filepath.Join(dir, "engine")
	executortest.WriteFakeEngine(t, binary, fmt.Sprintf(`#!/bin/sh
read -r request
exec 3< %q || exit 1
( read -r _ <&3 ) >/dev/null </dev/null &
printf '%%s\n' '{"action":"complete","task_id":"fixture","evidence":[]}'
exit 0
`, fifo))
	parent := coreexecutor.WithAttemptDrain(t.Context())
	ctx, release := coreexecutor.ExecutionAttemptContext(parent, time.Hour)
	defer release()
	receipt := newStdioDrainReceipt(parent)
	ctx = execproc.WithProcessEvidenceCollector(ctx, receipt)
	// Keep the real census and leave the holder under FIFO cleanup control
	// by withholding the probe's optional identity signalling capability.
	ctx = execproc.WithProcessIdentityProbe(ctx, struct{ execproc.ProcessIdentityProbe }{procidentity.ExecutionProbe{}})
	events, err := NewStdioExecutor(binary).Execute(ctx, dir, &executor.Quest{Task: executor.TaskIdentity{ID: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	complete := false
	done := make(chan struct{})
	go func() {
		defer close(done)
		for event := range events {
			if result, ok := event.(executor.CompleteEvent); ok && result.TaskID == "fixture" {
				complete = true
			}
		}
	}()

	// After the wait delay, WaitObserved's post-join census spends its whole
	// cleanup budget (2 s in core/execproc) on the live holder before it can
	// report the drain unproven; the rest is scheduling margin.
	const censusSlack = 5 * time.Second
	select {
	case <-done:
		select {
		case evidence := <-receipt.finished:
			if !evidence.Joined || evidence.DrainKnown || !coreexecutor.AttemptDrainFromContext(parent).Unknown() {
				t.Errorf("expected joined engine with unproven drain, got %+v", evidence)
			}
		default:
			t.Error("stdio stream closed without typed drain evidence")
		}
	case <-time.After(execproc.StdioWaitDelay + censusSlack):
		t.Error("stdio stream did not close while a descendant held stderr")
		releaseHolder()
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("stdio cleanup failed")
		}
	}
	if !complete {
		t.Error("stdio stream did not deliver the complete event for fixture")
	}
}

// TestStdioPendingEventSendHonoursCancellation verifies that a consumer that
// stops reading with the 16-slot buffer full cannot wedge the reader goroutine:
// a pending send selects on ctx.Done(). Child stdout yields frames, EOF, or
// FrameSizeError from ReadFrame, so this exercises the cancellation behavior
// shared by the event send and its sibling that reports other read failures.
func TestStdioPendingEventSendHonoursCancellation(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "engine")
	ready := filepath.Join(dir, "events-written")
	executortest.WriteFakeEngine(t, binary, fmt.Sprintf(`#!/bin/sh
read -r request
i=0
while [ "$i" -lt 17 ]; do
    printf '%%s\n' '{"action":"progress","task_id":"fixture","percentage":50}'
    i=$((i+1))
done
: > %q
exit 0
`, ready))
	parent := coreexecutor.WithAttemptDrain(t.Context())
	ctx, release := coreexecutor.ExecutionAttemptContext(parent, time.Hour)
	defer release()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	receipt := newStdioDrainReceipt(parent)
	ctx = execproc.WithProcessEvidenceCollector(ctx, receipt)
	events, err := NewStdioExecutor(binary).Execute(ctx, dir, &executor.Quest{Task: executor.TaskIdentity{ID: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}

	readyDeadline := time.After(5 * time.Second)
	poll := time.NewTicker(5 * time.Millisecond)
waitForBuffer:
	for {
		if _, err := os.Stat(ready); err == nil && len(events) == 16 {
			break
		}
		select {
		case <-readyDeadline:
			t.Error("fake engine did not fill the stdio event buffer")
			break waitForBuffer
		case <-poll.C:
		}
	}
	poll.Stop()
	cancel()

	shutdown, stop := context.WithTimeout(t.Context(), execproc.EngineTerminationGrace+3*time.Second)
	defer stop()
	// Reading a buffered event could unblock an unconditional send. Wait for
	// the join first so only cancellation can release a pending send.
	reportedBlocked := false
	select {
	case <-receipt.finished:
	case <-shutdown.Done():
		t.Error("stdio stream blocked on a pending send after cancellation")
		reportedBlocked = true
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range events {
		}
	}()
	select {
	case <-done:
	case <-shutdown.Done():
		if !reportedBlocked {
			t.Error("stdio stream blocked on a pending send after cancellation")
		}
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Fatal("stdio cleanup failed")
		}
	}
}

type stdioDrainReceipt struct {
	*coreexecutor.AttemptDrain
	finished chan execproc.ProcessEvidence
}

func newStdioDrainReceipt(parent context.Context) *stdioDrainReceipt {
	return &stdioDrainReceipt{
		AttemptDrain: coreexecutor.AttemptDrainFromContext(parent),
		finished:     make(chan execproc.ProcessEvidence, 1),
	}
}

func (r *stdioDrainReceipt) Finished(ctx context.Context, evidence execproc.ProcessEvidence) error {
	if err := r.AttemptDrain.Finished(ctx, evidence); err != nil {
		return err
	}
	r.finished <- evidence
	return nil
}
