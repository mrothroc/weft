//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/procidentity"
)

// Only Complete is legal in these fixtures: a secondary report is an error.
type captureDrainSource struct {
	coreexec.TaskSource
	entered chan context.Context
	release chan struct{}
	calls   int
	err     error
}

func (s *captureDrainSource) Complete(ctx context.Context, _ string, _ coreexec.RunResult) error {
	s.calls++
	s.entered <- ctx
	select {
	case <-s.release:
		return errors.Join(ctx.Err(), s.err)
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (s *captureDrainSource) Fail(context.Context, string, string) error {
	s.calls++
	return errors.New("secondary Fail")
}
func (s *captureDrainSource) Escalate(context.Context, string, coreexec.EscalationEvent) error {
	s.calls++
	return errors.New("secondary Escalate")
}

type captureDrainCheckpoint struct {
	coreexec.CheckpointStore
	path    string
	deleted int
}

// This provider fixture advances authority only through its explicit clock.
// A retained row is evidence of the old acquisition, never a new grant.
type captureSuccessorAuthority struct {
	coreexec.TaskSource
	old          *captureDrainSource
	now, expires time.Time
	current      coreexec.LeaseRef
	granted      bool
	newComplete  int
}

func (a *captureSuccessorAuthority) check(ctx context.Context, token string) error {
	binding, ok := coreexec.LeaseBindingFromContext(ctx)
	if !ok || !a.now.Before(a.expires) || token != a.current.Token || binding.Lease != a.current {
		return coreexec.ErrLeaseLost
	}
	return nil
}
func (a *captureSuccessorAuthority) Complete(ctx context.Context, token string, result coreexec.RunResult) error {
	if err := a.check(ctx, token); err != nil {
		return err
	}
	if token == "old" {
		return a.old.Complete(ctx, token, result)
	}
	a.newComplete++
	return nil
}
func (a *captureSuccessorAuthority) Progress(ctx context.Context, token string, _ int, _ string) error {
	return a.check(ctx, token)
}
func (a *captureSuccessorAuthority) LeaseTask(context.Context) (*coreexec.TaskLease, error) {
	if a.granted || a.now.Before(a.expires) {
		return nil, coreexec.ErrNoTasks
	}
	a.granted = true
	a.current = coreexec.LeaseRef{Token: "successor", Generation: "2"}
	a.expires = a.now.Add(time.Minute)
	return &coreexec.TaskLease{TaskID: "capture-task", LeaseToken: a.current.Token, LeaseGeneration: a.current.Generation}, nil
}

func testCaptureCheckpointSuccessor(t *testing.T, a *captureSuccessorAuthority, checkpoint *captureDrainCheckpoint, request coreexec.Finalization) {
	t.Helper()
	before, err := os.ReadFile(checkpoint.path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = a.LeaseTask(t.Context()); !errors.Is(err, coreexec.ErrNoTasks) {
		t.Fatal("successor granted before authoritative expiry", err)
	}
	a.now = a.expires // A provider-clock barrier, never a sleep or local-context deadline.
	lease, err := a.LeaseTask(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	old := coreexec.LeaseRef{Token: "old", Generation: "1"}
	for _, ref := range []coreexec.LeaseRef{old, {Token: "successor", Generation: "1"}, {Token: "old", Generation: "2"}} {
		ctx := coreexec.WithLeaseBinding(t.Context(), coreexec.LeaseBinding{TaskID: lease.TaskID, Lease: ref})
		if err = a.Progress(ctx, ref.Token, 0, "stale effect"); !errors.Is(err, coreexec.ErrLeaseLost) {
			t.Fatal("old or mixed acquisition admitted an effect", err)
		}
	}
	ctx := coreexec.WithLeaseBinding(t.Context(), coreexec.LeaseBinding{TaskID: lease.TaskID, Lease: a.current})
	f := coreexec.NewRunFinalizer(ctx, coreexec.RunFinalizerConfig{Lease: *lease, Source: a})
	if err = f.Finalize(ctx, request); err != nil {
		t.Fatal("successor terminal report refused", err)
	}
	after, err := os.ReadFile(checkpoint.path)
	if err != nil || string(before) != string(after) || checkpoint.deleted != 0 || a.old.calls != 1 || a.newComplete != 1 {
		t.Fatal("successor replaced old evidence or reused its terminal authority", err)
	}
}

func (s *captureDrainCheckpoint) DeleteCheckpoint(context.Context, string) error {
	s.deleted++
	return os.Remove(s.path)
}

func testCaptureLossContract(t *testing.T, c *workerLogCapture, control *os.File, mode string) {
	t.Helper()
	if mode == "inherited-sigpipe" {
		// Notify is caught by the Go parent, never SIG_IGN inherited across exec.
		if err := c.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-c.done
		cmd := exec.Command("/bin/cat")
		cmd.Stdin = strings.NewReader("ACTUAL_ENGINE_WRITE\n")
		cmd.Stdout = os.Stdout
		err := cmd.Run()
		var exited *exec.ExitError
		if !errors.As(err, &exited) {
			t.Fatalf("engine write did not terminate: %v", err)
		}
		status, ok := exited.Sys().(syscall.WaitStatus)
		if !ok || !status.Signaled() || status.Signal() != syscall.SIGPIPE {
			t.Fatalf("expected inherited engine SIGPIPE, got %v", err)
		}
		_, _ = io.WriteString(control, "ENGINE_SIGPIPE\n")
		_ = c.Close()
		return
	}
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	stop := c.superviseCapture(cancel)
	defer func() { _ = c.Close(); _ = stop() }()
	if mode == "live-engine" {
		engine, forwarded := startRawEngine(t, ctx, "group", coreexec.VerbosityVerbose, rawCaptureSecret[:len(rawCaptureSecret)/2])
		waitForwarded(t, ctx, forwarded)
		var leader, grandchild int
		if _, err := fmt.Sscanf(engine.forwarded.seen, "GROUP_FIXTURE parent=%d child=%d", &leader, &grandchild); err != nil || leader <= 1 || grandchild <= 1 {
			t.Fatalf("group fixture identities missing: %v", err)
		}
		if _, err := fmt.Fprintf(control, "ENGINE_GROUP %d %d\n", leader, grandchild); err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadFull(os.NewFile(4, "loss-release"), make([]byte, 1)); err != nil {
			t.Fatal(err)
		}
		if err := c.cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		<-ctx.Done()
		// Real cliexec pump closes events only after its execproc wait and stdio join.
		finishRawEngine(t, engine, false)
		for _, pid := range []int{leader, grandchild} {
			deadline := time.NewTimer(3 * time.Second)
			tick := time.NewTicker(time.Millisecond)
			for {
				_, err := procidentity.Probe(pid)
				if errors.Is(err, procidentity.ErrProcessGone) || errors.Is(err, procidentity.ErrProcessExited) {
					break
				}
				select {
				case <-tick.C:
				case <-deadline.C:
					_, _ = fmt.Fprintf(control, "ENGINE_PROBE_FAILED pid=%d error=%v\n", pid, err)
					t.Fatalf("original fixture process can still write workspace: pid=%d err=%v", pid, err)
				}
			}
			tick.Stop()
			deadline.Stop()
		}
		// Release the old workspace-write barrier only after both fixture
		// processes are confirmed stopped. No elapsed quiet period is evidence.
		lateWrite := filepath.Join(filepath.Dir(engine.listener.Name()), "workspace-write-after-release")
		release, err := os.OpenFile(engine.listener.Name(), os.O_RDWR, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := release.Write([]byte("F"))
		closeErr := release.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatal(writeErr, closeErr)
		}
		if _, err = os.Stat(lateWrite); !os.IsNotExist(err) {
			t.Fatal("old engine crossed workspace-write barrier", err)
		}
		if stop() == nil {
			t.Fatal("collector failure lost after engine unwind")
		}
		// stop is single-owner; prevent the deferred second call.
		stop = func() error { return nil }
		_, _ = io.WriteString(control, "ENGINE_UNWOUND\n")
		return
	}
	checkpoint := &captureDrainCheckpoint{path: filepath.Join(t.TempDir(), "checkpoint.json")}
	if err := os.WriteFile(checkpoint.path, []byte(`{"lease_token":"old","lease_generation":"1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	source := &captureDrainSource{entered: make(chan context.Context, 1), release: make(chan struct{})}
	if mode == "pending-uncertain" || mode == "pending-successor" {
		source.err = errors.New("transport receipt unavailable")
	}
	var authority *captureSuccessorAuthority
	var taskSource coreexec.TaskSource = source
	if mode == "pending-successor" {
		now := time.Unix(100, 0)
		authority = &captureSuccessorAuthority{old: source, now: now, expires: now.Add(time.Minute), current: coreexec.LeaseRef{Token: "old", Generation: "1"}}
		taskSource = authority
	}
	leaseCtx := coreexec.WithLeaseBinding(ctx, coreexec.LeaseBinding{TaskID: "capture-task", Lease: coreexec.LeaseRef{Token: "old", Generation: "1"}})
	f := coreexec.NewRunFinalizer(leaseCtx, coreexec.RunFinalizerConfig{Lease: coreexec.TaskLease{TaskID: "capture-task", LeaseToken: "old", LeaseGeneration: "1"}, Source: taskSource, Checkpoints: checkpoint})
	request := coreexec.Finalization{Payload: coreexec.TerminalPayload{Kind: coreexec.TerminalReportComplete}}
	prepared, err := f.Prepare(leaseCtx, request)
	if err != nil {
		t.Fatal(err)
	}
	originalDeadline, ok := prepared.Deadline()
	if !ok {
		t.Fatal("missing terminal drain deadline")
	}
	result := make(chan error, 1)
	go func() { result <- f.Finalize(leaseCtx, request) }()
	reportCtx := <-source.entered
	if err = c.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-ctx.Done()
	if !errors.Is(ctx.Err(), context.Canceled) || errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		t.Fatal("collector loss changed local-stop classification")
	}
	deadline, ok := reportCtx.Deadline()
	if reportCtx.Err() != nil || !ok || !deadline.Equal(originalDeadline) {
		t.Fatal("collector stop cancelled or extended frozen report")
	}
	close(source.release)
	select {
	case err = <-result:
	case <-time.After(8 * time.Second):
		t.Fatal("terminal delivery did not drain")
	}
	if source.calls != 1 {
		t.Fatalf("terminal calls = %d", source.calls)
	}
	_, statErr := os.Stat(checkpoint.path)
	if source.err == nil {
		if err != nil || !os.IsNotExist(statErr) || checkpoint.deleted != 1 {
			t.Fatalf("accepted receipt cleanup: %v, %v, %d", err, statErr, checkpoint.deleted)
		}
	} else {
		var report *coreexec.TerminalReportError
		if !errors.As(err, &report) || statErr != nil || checkpoint.deleted != 0 {
			t.Fatalf("uncertain delivery lost checkpoint/type: %v, %v, %d", err, statErr, checkpoint.deleted)
		}
	}
	if authority != nil {
		testCaptureCheckpointSuccessor(t, authority, checkpoint, request)
	}
	if stop() == nil {
		t.Fatal("drained terminal outcome hid collector failure")
	}
	stop = func() error { return nil }
	_, _ = fmt.Fprintf(control, "TERMINAL_DRAINED %s\n", mode)
}

func TestWorkerLogCollectorLossDrainsContracts(t *testing.T) {
	for _, mode := range []string{"pending-accepted", "pending-uncertain", "pending-successor", "live-engine", "inherited-sigpipe"} {
		t.Run(mode, func(t *testing.T) {
			want := "TERMINAL_DRAINED " + mode
			if mode == "live-engine" {
				want = "ENGINE_UNWOUND"
			}
			if mode == "inherited-sigpipe" {
				want = "ENGINE_SIGPIPE"
			}
			if receipt := transportFixture(t, mode, ""); receipt != want {
				t.Fatalf("contract receipt=%q want=%q", receipt, want)
			}
		})
	}
}
