//go:build darwin || linux

package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/timefmt"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/procidentity"
)

func TestWorkerStartupCollectorBirthRoundTrip(t *testing.T) {
	pid := os.Getpid()
	identity, err := procidentity.Probe(pid)
	if err != nil {
		t.Fatal(err)
	}
	_, offset := identity.StartedAt.Zone()
	otherZone := time.FixedZone("fixture-offset", offset+3600)
	for _, tc := range []struct {
		name    string
		birth   time.Time
		matches bool
	}{
		{"same_instant_different_zone", identity.StartedAt.In(otherZone), true},
		{"different_birth", identity.StartedAt.Add(time.Second).In(otherZone), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			controlR, controlW, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			statusR, statusW, err := os.Pipe()
			if err != nil {
				_ = controlR.Close()
				_ = controlW.Close()
				t.Fatal(err)
			}
			defer func() { _ = controlR.Close(); _ = controlW.Close(); _ = statusR.Close(); _ = statusW.Close() }()
			boot := &headlessStartup{status: statusW}
			if err = boot.writeCollectorIdentity(pid, tc.birth); err != nil {
				t.Fatal(err)
			}
			if err = boot.writeStatus("PREPARED birth-test\n"); err != nil {
				t.Fatal(err)
			}
			var wire bytes.Buffer
			launch := &headlessWorkerLaunch{control: controlW, status: statusR, attempt: "birth-test", deadline: time.Now().Add(5 * time.Second), reader: bufio.NewReader(io.TeeReader(statusR, &wire))}
			err = launch.awaitAndCommit(t.Context())
			if want := fmt.Sprintf("COLLECTOR %d %s\n", pid, timefmt.Format(tc.birth)); !strings.HasPrefix(wire.String(), want) {
				t.Fatalf("noncanonical process-birth token: got %q want prefix %q", wire.String(), want)
			}
			if tc.matches {
				if err != nil || launch.collector.pid != pid || !launch.collector.started.Equal(identity.StartedAt) {
					t.Fatalf("birth round trip failed: %v identity=%+v", err, launch.collector)
				}
			} else if err == nil || !strings.Contains(err.Error(), "collector birth mismatch") || launch.collector.pid != 0 {
				t.Fatalf("different birth accepted: %v identity=%+v", err, launch.collector)
			}
			if err = controlR.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
				t.Fatal(err)
			}
			decision, err := io.ReadAll(controlR)
			if err != nil {
				t.Fatal(err)
			}
			wantDecision := ""
			if tc.matches {
				wantDecision = "COMMIT birth-test\n"
			}
			if string(decision) != wantDecision {
				t.Fatalf("decision=%q want=%q", decision, wantDecision)
			}
		})
	}
}

func TestWorkerStartupActualBootstrapRejectsInvalidBoot(t *testing.T) {
	binary := actualCollectorBinary(t)
	for _, mode := range []string{"expired", "wrong-direction"} {
		t.Run(mode, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			sr, sw, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = r.Close(); _ = w.Close(); _ = sr.Close(); _ = sw.Close() }()
			if _, err = io.WriteString(w, "START 1 fixture 1\n"); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			invalidRuntime := t.TempDir()
			if err = os.Chmod(invalidRuntime, 0755); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, binary, "worker", "start", "--"+flagHeadlessWorkerID, "fixture", "--"+flagHeadlessLogPath, filepath.Join(dir, "worker.log"))
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "WEFT_RUNTIME_DIR="+invalidRuntime)
			cmd.ExtraFiles = []*os.File{r, sw}
			want := "headless startup deadline expired"
			if mode == "wrong-direction" {
				cmd.ExtraFiles[0] = w
				want = "capture descriptor direction mismatch"
			}
			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), want) {
				t.Fatalf("actual early worker bootstrap %s: %v %s", mode, err, out)
			}
			if _, err = os.Stat(filepath.Join(dir, "worker.log")); !os.IsNotExist(err) {
				t.Fatal("invalid startup launched capture")
			}
		})
	}
}

type startupQueuedWork struct {
	executor.CheckpointStore
	lists, polls   atomic.Int32
	listed, polled chan struct{}
}

func (q *startupQueuedWork) ListCheckpoints(context.Context) ([]executor.GateCheckpoint, error) {
	if q.lists.Add(1) == 1 {
		close(q.listed)
	}
	return nil, nil
}
func (q *startupQueuedWork) LeaseTask(ctx context.Context) (*executor.TaskLease, error) {
	if q.polls.Add(1) == 1 {
		close(q.polled)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestWorkerStartupCommitGatesRealLoopResumeAndPolling(t *testing.T) {
	for _, decision := range []string{"abort", "commit"} {
		t.Run(decision, func(t *testing.T) {
			ctx, cancel := context.WithCancelCause(t.Context())
			defer cancel(nil)
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = r.Close(); _ = w.Close() }()
			b := &headlessStartup{ctx: ctx, cancel: cancel, status: w, attempt: "loop", deadline: time.Now().Add(time.Minute), decision: make(chan error)}
			backend := &countedStartupLifecycle{fixedRegisterLifecycle: fixedRegisterLifecycle{resp: coreworker.RegisterResponse{Accepted: true}}}
			ready := newReadyAfterRegister(backend, b.ready)
			ready.startup = b
			q := &startupQueuedWork{listed: make(chan struct{}), polled: make(chan struct{})}
			loop := coreworker.NewWorkerLoop(q, nil, ready, nil, nil, nil, coreworker.WorkerIdentity{}, 1, time.Millisecond, time.Millisecond)
			loop.SetCheckpointStore(q)
			done := make(chan error, 1)
			go func() { done <- loop.Run(ctx) }()
			if err = r.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
				t.Fatal(err)
			}
			line, err := bufio.NewReader(r).ReadString('\n')
			if err != nil || line != "PREPARED loop\n" {
				t.Fatalf("real loop readiness: %q %v", line, err)
			}
			if q.lists.Load() != 0 || q.polls.Load() != 0 {
				t.Fatal("checkpoint resume or leasing before COMMIT")
			}
			if decision == "commit" {
				b.committed.Store(true)
				select {
				case b.decision <- nil:
				case <-time.After(time.Second):
					t.Fatal("commit was not consumed")
				}
				select {
				case <-q.polled:
				case <-time.After(time.Second):
					t.Fatal("committed worker did not poll")
				}
				if q.lists.Load() != 1 {
					t.Fatal("committed worker did not enter checkpoint resume")
				}
			}
			cancel(errors.New("owned startup abort"))
			select {
			case <-done:
			case <-time.After(6 * time.Second):
				t.Fatal("startup cancellation did not join real loop")
			}
			if decision == "abort" && (q.lists.Load() != 0 || q.polls.Load() != 0) {
				t.Fatal("refused worker acquired work")
			}
			if backend.calls != 1 {
				t.Fatal("unexpected late registration")
			}
		})
	}
}

func TestWorkerStartupProtocolChild(t *testing.T) {
	mode := os.Getenv("WEFT_TEST_STARTUP_ROLE")
	if mode == "" {
		t.Skip("subprocess helper")
	}
	b, err := consumeHeadlessStartup()
	if err != nil {
		t.Fatal(err)
	}
	defer b.finish()
	if mode == "roster-exit" {
		// Closing the real status pipe without PREPARED refuses the parent.
		return
	}
	if mode == "roster-ready" {
		reg, err := runtimeregistry.NewWithInputs(runtimepath.CaptureProcess().Paths)
		if err != nil {
			t.Fatal(err)
		}
		lifecycle := &fixedRegisterLifecycle{resp: coreworker.RegisterResponse{Accepted: true}}
		ready := newReadyAfterRegister(lifecycle, func() error {
			if err := writeSelfEntry(reg, os.Getenv("WEFT_TEST_ROSTER_ID"), runtimeregistry.ModeHeadless, ""); err != nil {
				return err
			}
			return b.ready()
		})
		ready.startup = b
		if reply, err := ready.Register(b.ctx, coreworker.WorkerIdentity{}); err != nil || !reply.Accepted || !b.committed.Load() {
			t.Fatalf("roster helper failed to commit: %+v %v", reply, err)
		}
		if err := os.WriteFile(os.Getenv("WEFT_TEST_STARTUP_MARKER"), []byte("committed"), 0600); err != nil { // #nosec G703 -- Parent-owned test marker.
			t.Fatal(err)
		}
		// The parent owns termination and intentionally leaves the entry behind.
		// Bound the child lifetime if the test parent is interrupted.
		select {
		case <-b.ctx.Done():
		case <-time.After(time.Minute):
			t.Fatal("parent did not terminate ready child")
		}
		return
	}
	if mode == "hold" || mode == "stuck" {
		if err = b.writeStatus("AT_BARRIER\n"); err != nil {
			t.Fatal(err)
		}
		if mode == "stuck" {
			select {}
		}
		<-b.ctx.Done()
		return
	}
	if err = b.ready(); err != nil {
		return
	}
	if !b.committed.Load() {
		t.Fatal("work before commit")
	}
	if err = os.WriteFile(os.Getenv("WEFT_TEST_STARTUP_MARKER"), []byte("resumed"), 0600); err != nil { // #nosec G703 -- Parent-owned test marker.
		t.Fatal(err)
	}
}
func startupFixture(t *testing.T, mode string, inputs runtimepath.ProcessInputs) *headlessWorkerLaunch {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, "WEFT_TEST_STARTUP_ROLE", mode).Inputs
	inputs.Paths = fixtureEnvironment(fixtureInputs{inputs.Paths}, "WEFT_TEST_STARTUP_MARKER", filepath.Join(t.TempDir(), "resumed")).Inputs
	p, err := spawnOwnedHeadlessWorker(exe, []string{"-test.run=^TestWorkerStartupProtocolChild$"}, inputs.WorkingDir, time.Now().Add(5*time.Second), inputs)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.cmd.Process.Kill(); _ = p.status.Close(); _ = p.control.Close() })
	return p
}
func TestWorkerStartupCommit(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	p := startupFixture(t, "prepare", inputs)
	if err := p.awaitAndCommit(t.Context()); err != nil {
		_ = p.abort()
		t.Fatal(err)
	}
	if err := p.cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(startupMarker(p)); err != nil { // #nosec G703 -- Parent-owned test marker.
		t.Fatal("committed work did not resume", err)
	}
}
func TestWorkerStartupAbortAtBarrier(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	p := startupFixture(t, "hold", inputs)
	p.reader = bufio.NewReader(p.status)
	line, err := p.reader.ReadString('\n')
	if err != nil || line != "AT_BARRIER\n" {
		t.Fatal(line, err)
	}
	// Expiry is injected AFTER the child has reached its setup barrier.
	p.deadline = time.Now().Add(-time.Second)
	expired := make(chan error, 1)
	go func() { expired <- p.awaitAndCommit(t.Context()) }()
	select {
	case err = <-expired:
		if err == nil {
			t.Fatal("expired startup committed")
		}
	case <-time.After(time.Second):
		_ = p.control.Close()
		t.Fatal("expired startup received a fresh readiness window")
	}

	if err = p.abort(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(startupMarker(p)); !os.IsNotExist(err) { // #nosec G703 -- Parent-owned test marker.
		t.Fatal("refused startup resumed")
	}
}
func TestWorkerStartupHardAbortRetainsUncertainty(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	p := startupFixture(t, "stuck", inputs)
	p.reader = bufio.NewReader(p.status)
	if _, err := p.reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	fired := make(chan time.Time)
	close(fired)
	p.abortTimeout = fired
	if err := p.abort(); err == nil || !strings.Contains(err.Error(), "unconfirmed") {
		t.Fatal("hard abort claimed clean rollback", err)
	}
}
func TestWorkerStartupAbortRetainsCollectorIdentityUncertainty(t *testing.T) {
	inputs := runtimepath.CaptureProcess()
	t.Parallel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	collector := exec.Command("/bin/cat")
	collector.Stdin = r
	if err = collector.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = collector.Process.Kill(); _ = collector.Wait() })
	identity, err := procidentity.Probe(collector.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	p := startupFixture(t, "hold", inputs)
	p.reader = bufio.NewReader(p.status)
	if _, err = p.reader.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	// A changed executable can be an exec or an unlinked rebuilt binary. It
	// cannot prove disappearance of the declared PID/birth instance.
	p.collector = collectorStartupIdentity{pid: collector.Process.Pid, started: identity.StartedAt, exe: identity.Exe + "-changed"}
	if err = p.abort(); err == nil || !strings.Contains(err.Error(), "unconfirmed") {
		t.Fatalf("live collector identity change treated as disappearance: %v", err)
	}
}
func TestWorkerStartupPreparedWaitsForCommit(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	b := &headlessStartup{ctx: ctx, cancel: cancel, status: w, attempt: "test", deadline: time.Now().Add(time.Minute), decision: make(chan error)}
	done := make(chan error, 1)
	go func() { done <- b.ready() }()
	if err = r.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(r).ReadString('\n')
	if err != nil || line != "PREPARED test\n" {
		t.Fatal(line, err)
	}
	select {
	case <-done:
		t.Fatal("registration returned before commit")
	default:
	}
	b.committed.Store(true)
	consumed := make(chan struct{})
	go func() {
		select {
		case b.decision <- nil:
			close(consumed)
		case <-ctx.Done():
		}
	}()
	select {
	case <-consumed:
	case <-time.After(time.Second):
		t.Fatal("registration gate did not consume commit")
	}

	if err = <-done; err != nil {
		t.Fatal(err)
	}
}
func TestWorkerStartupCancelledRegistrationHasNoReady(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	cancel(errors.New("startup refused"))
	b := &headlessStartup{ctx: ctx, deadline: time.Now().Add(time.Minute)}
	called := false
	backend := &countedStartupLifecycle{fixedRegisterLifecycle: fixedRegisterLifecycle{resp: coreworker.RegisterResponse{Accepted: true}}}
	lifecycle := newReadyAfterRegister(backend, func() error { called = true; return nil })
	lifecycle.startup = b
	if _, err := lifecycle.Register(ctx, coreworker.WorkerIdentity{}); err == nil || called || backend.calls != 0 {
		t.Fatal("cancelled attempt registered/acknowledged")
	}
}
func TestWorkerStartupMalformedCommitRefuses(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close(); _ = w.Close() }()
	status, childStatus, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = status.Close(); _ = childStatus.Close() }()
	p := &headlessWorkerLaunch{control: w, status: status, attempt: "expected", deadline: time.Now().Add(time.Minute)}
	if _, err = io.WriteString(childStatus, "PREPARED wrong\n"); err != nil {
		t.Fatal(err)
	}
	if err = p.awaitAndCommit(t.Context()); err == nil {
		t.Fatal("wrong attempt accepted")
	}
}

type countedStartupLifecycle struct {
	fixedRegisterLifecycle
	calls int
}

type heldStartupRegistration struct {
	fixedRegisterLifecycle
	entered          chan context.Context
	release          chan struct{}
	metadataAccepted bool
}

func (b *heldStartupRegistration) Register(ctx context.Context, _ coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	b.entered <- ctx
	<-b.release
	b.metadataAccepted = true // Deliberately ignores cancellation, like an uncooperative peer.
	return coreworker.RegisterResponse{Accepted: true}, nil
}
func TestWorkerStartupRegistrationAbortBoundary(t *testing.T) {
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	b := &headlessStartup{ctx: ctx, deadline: time.Now().Add(5 * time.Second)}
	backend := &heldStartupRegistration{entered: make(chan context.Context, 1), release: make(chan struct{})}
	readyPublished := false
	r := newReadyAfterRegister(backend, func() error { readyPublished = true; return nil })
	r.startup = b
	done := make(chan error, 1)
	go func() { _, err := r.Register(ctx, coreworker.WorkerIdentity{}); done <- err }()
	rpcCtx := <-backend.entered
	deadline, ok := rpcCtx.Deadline()
	if !ok || !deadline.Equal(b.deadline) {
		t.Fatal("initial Register received a different startup deadline")
	}
	cancel(errors.New("owned startup refused while Register was pending"))
	close(backend.release)
	select {
	case err := <-done:
		if err == nil || readyPublished || !backend.metadataAccepted {
			t.Fatalf("late registration published readiness: err=%v ready=%t remote_metadata=%t", err, readyPublished, backend.metadataAccepted)
		}
	case <-time.After(time.Second):
		t.Fatal("late Register did not return after its barrier was released")
	}
}

func (b *countedStartupLifecycle) Register(ctx context.Context, id coreworker.WorkerIdentity) (coreworker.RegisterResponse, error) {
	b.calls++
	return b.fixedRegisterLifecycle.Register(ctx, id)
}

func startupMarker(p *headlessWorkerLaunch) string {
	value, _ := (runtimepath.ProcessInputs{Paths: runtimepath.Inputs{Environment: p.cmd.Env}}).LookupEnv("WEFT_TEST_STARTUP_MARKER")
	return value
}
