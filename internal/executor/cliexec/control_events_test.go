package cliexec

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	iexecutor "wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestCollectedControlsPrecedeCompletion(t *testing.T) {
	// Live progress may arrive anywhere before completion. The collected
	// control must precede completion so the consumer observes the session
	// before returning success.
	const stdout = "answer"
	wantControl := iexecutor.NativeSessionEvent{
		Session:       executor.AffinitySession{Engine: "fake", SessionID: "fixture-session", Model: "fixture-model"},
		ReportedModel: "fixture-reported-model",
	}
	rejection := errors.New("control rejected")
	for _, tc := range []struct {
		name    string
		barrier bool
		reject  bool
	}{
		{name: "fast-exit"},
		{name: "progress-before-exit", barrier: true},
		{name: "fast-exit-rejected", reject: true},
		{name: "progress-before-rejection", barrier: true, reject: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			script := "#!/bin/sh\nprintf " + stdout + "\n"
			var release *os.File
			if tc.barrier {
				releasePath := filepath.Join(workspace, "release")
				if output, err := exec.CommandContext(t.Context(), "mkfifo", releasePath).CombinedOutput(); err != nil {
					t.Fatalf("create release FIFO: %v: %s", err, output)
				}
				var err error
				release, err = os.OpenFile(releasePath, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = release.Close() }()
				script += "read -r release < release\n"
			}
			path := filepath.Join(t.TempDir(), "fake")
			executortest.WriteFakeEngine(t, path, script)

			cli := &CLIExecutor{Binary: path, Stdin: true, Verbosity: executor.VerbosityQuiet}
			cli.CollectedControls = func(result execproc.Result) ([]iexecutor.Event, error) {
				if result.Stdout != stdout {
					t.Errorf("collector stdout = %q, want %q", result.Stdout, stdout)
				}
				if tc.reject {
					return nil, rejection
				}
				return []iexecutor.Event{wantControl}, nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			ch, err := cli.Execute(ctx, workspace, newQuest("item", "prompt"))
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			defer func() {
				cancel()
				drain(t, ch)
			}()

			var sawProgress, sawControl, sawTerminal bool
			for event := range ch {
				if sawTerminal {
					t.Fatalf("event after terminal event: %#v", event)
				}
				switch ev := event.(type) {
				case iexecutor.ProgressEvent:
					if ev.Output != stdout {
						t.Fatalf("progress output = %q, want %q", ev.Output, stdout)
					}
					if tc.barrier && !sawProgress {
						// Release the fake only after the progress pump has read its stdout.
						if _, err := release.WriteString("exit\n"); err != nil {
							t.Fatal(err)
						}
					}
					sawProgress = true
				case iexecutor.NativeSessionEvent:
					if tc.reject || sawControl || ev != wantControl {
						t.Fatalf("unexpected collected control: %#v", ev)
					}
					sawControl = true
				case iexecutor.CompleteEvent:
					if tc.reject || !sawControl {
						t.Fatalf("unexpected completion: %#v (collected control seen: %t)", ev, sawControl)
					}
					sawTerminal = true
				case iexecutor.FailedEvent:
					if !tc.reject || !errors.Is(ev.Err, rejection) {
						t.Fatalf("unexpected failure: %#v", ev)
					}
					sawTerminal = true
				default:
					t.Fatalf("unexpected event: %#v", event)
				}
			}
			if !sawTerminal || (tc.barrier && !sawProgress) {
				t.Fatalf("incomplete stream: progress=%t, control=%t, terminal=%t (context: %v)", sawProgress, sawControl, sawTerminal, ctx.Err())
			}
		})
	}
}
func TestControlProducerCancellationJoins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "fake")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nprintf answer\n"), 0700); err != nil {
		t.Fatal(err)
	}
	collected := make(chan struct{})
	events := make([]iexecutor.Event, 40)
	for i := range events {
		events[i] = iexecutor.NativeSessionEvent{}
	}
	cli := &CLIExecutor{Binary: path, Stdin: true, CollectedControls: func(execproc.Result) ([]iexecutor.Event, error) { close(collected); return events, nil }}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	ch, err := cli.Execute(ctx, t.TempDir(), newQuest("item", "prompt"))
	if err != nil {
		t.Fatal(err)
	}
	<-collected
	cancel()
	done := make(chan struct{})
	go func() {
		for range ch {
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("producer failed to join after cancellation")
	}
}

func TestControlPumpCancellationWaitsForResult(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	ch := make(chan iexecutor.Event, 1)
	result := make(chan execproc.Result)
	done := make(chan struct{})
	cli := &CLIExecutor{}
	go func() { cli.pumpEvents(ctx, ch, "item", executor.NewRingBuffer(1024), result); close(done) }()
	cancel()
	select {
	case <-done:
		t.Fatal("producer returned before subprocess joined")
	case <-time.After(40 * time.Millisecond):
	}
	result <- execproc.Result{Class: execproc.Cancelled, Err: context.Canceled}
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("producer did not close after join")
	}
	for ev := range ch {
		t.Fatal("cancellation emitted event", ev)
	}
}

func TestCollectedControlsFailureDiscardsPartialEvents(t *testing.T) {
	events := make(chan iexecutor.Event, 4)
	result := make(chan execproc.Result, 1)
	result <- execproc.Result{Class: execproc.Success, Stdout: "captured"}
	cli := &CLIExecutor{CollectedControls: func(execproc.Result) ([]iexecutor.Event, error) {
		return []iexecutor.Event{iexecutor.NativeSessionEvent{}}, errors.New("invalid control batch")
	}}
	cli.pumpEvents(t.Context(), events, "item", executor.NewRingBuffer(16), result)
	count := 0
	for event := range events {
		count++
		if failed, ok := event.(iexecutor.FailedEvent); !ok || failed.Reason != "invalid control batch" {
			t.Errorf("invalid batch escaped: %#v", event)
		}
	}
	if count != 1 {
		t.Fatalf("events=%d", count)
	}
}
