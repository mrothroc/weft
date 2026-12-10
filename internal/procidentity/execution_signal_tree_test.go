//go:build darwin || linux

package procidentity

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

func TestIdentitySignalTreeHelper(t *testing.T) {
	role := os.Getenv("WEFT_SIGNAL_TREE_ROLE")
	if role == "" {
		return
	}
	ready := os.NewFile(3, "ready")
	if role == "child" {
		exit := os.NewFile(4, "exit")
		if _, err := fmt.Fprintln(ready, os.Getpid()); err != nil {
			t.Fatal(err)
		}
		var token [1]byte
		_, _ = exit.Read(token[:])
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.Command(exe, "-test.run=^TestIdentitySignalTreeHelper$")
	child.Env = append(os.Environ(), "WEFT_SIGNAL_TREE_ROLE=child")
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	child.ExtraFiles = []*os.File{ready, os.NewFile(5, "child-exit")}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { _ = child.Wait(); _, _ = fmt.Fprintln(ready, "joined") }()
	var token [1]byte
	_, _ = os.NewFile(4, "leader-exit").Read(token[:])
}

type signalTreeProbe struct {
	child     atomic.Int64
	birth     atomic.Value
	refused   atomic.Bool
	seen      chan execproc.ProcessIdentity
	owned     chan struct{}
	signalled chan error
}

func (*signalTreeProbe) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	return (ExecutionProbe{}).Capture(ctx, pid)
}
func (p *signalTreeProbe) Census(ctx context.Context) ([]execproc.ProcessIdentity, error) {
	rows, err := (ExecutionProbe{}).Census(ctx)
	for _, row := range rows {
		if row.PID == int(p.child.Load()) {
			select {
			case p.seen <- row:
			default:
			}
			scope, _ := execproc.CensusScopeFromContext(ctx)
			for _, old := range scope.Owned {
				if old.PID == row.PID && old.Birth == row.Birth {
					select {
					case p.owned <- struct{}{}:
					default:
					}
				}
			}
		}
	}
	return rows, err
}
func (p *signalTreeProbe) SignalOwned(ctx context.Context, id execproc.ProcessIdentity) error {
	var err error
	if id.PID != int(p.child.Load()) || id.Birth != p.birth.Load() {
		p.refused.Store(true)
		err = fmt.Errorf("fixture refused signal to non-child identity: %+v", id)
	} else {
		err = (ExecutionProbe{}).SignalOwned(ctx, id)
	}
	select {
	case p.signalled <- err:
	default:
	}
	return err
}

func TestExecutionSignalDetachedDescendantAfterJoin(t *testing.T) {
	ready, readyWriter, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	leaderExit, releaseLeader, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	childExit, releaseChild, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	files := []*os.File{ready, readyWriter, leaderExit, releaseLeader, childExit, releaseChild}
	t.Cleanup(func() {
		for _, f := range files {
			_ = f.Close()
		}
	})
	if err := ready.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestIdentitySignalTreeHelper$")
	cmd.Env = append(os.Environ(), "WEFT_SIGNAL_TREE_ROLE=leader")
	cmd.ExtraFiles = []*os.File{readyWriter, leaderExit, childExit}
	execproc.ConfigureCommand(cmd)
	t.Cleanup(func() {
		_ = releaseChild.Close()
		_ = releaseLeader.Close()
		if cmd.Process != nil && cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	})
	probe := &signalTreeProbe{seen: make(chan execproc.ProcessIdentity, 1), owned: make(chan struct{}, 1), signalled: make(chan error, 1)}
	observer := &captureObserver{}
	ctx := execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(t.Context(), observer), probe)
	if err := execproc.StartObserved(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	line, err := bufio.NewReader(ready).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	probe.child.Store(int64(pid))
	var child execproc.ProcessIdentity
	select {
	case child = <-probe.seen:
	case <-time.After(5 * time.Second):
		t.Fatal("native census did not observe detached child")
	}
	if child.ParentPID != cmd.Process.Pid || child.Group != child.PID || child.Group == observer.started.Group || child.Birth == "" {
		t.Fatalf("detached parent-chain positive control missing: %+v", child)
	}
	probe.birth.Store(child.Birth)
	// Scope acknowledgement proves core retained the exact child before the
	// fixture permits the leader to exit and the child to be reparented.
	select {
	case <-probe.owned:
	case <-time.After(5 * time.Second):
		t.Fatal("core did not retain detached child before join")
	}
	_ = releaseLeader.Close()
	err = execproc.WaitObserved(ctx, cmd)
	evidence := observer.finished
	if probe.refused.Load() {
		t.Fatal("cleanup attempted to signal a process outside its fixture")
	}
	found := false
	for _, id := range evidence.Owned {
		if id.PID == child.PID && id.Birth == child.Birth {
			found = true
		}
	}
	if !evidence.Joined {
		t.Fatalf("detached command did not join: %v %+v", err, evidence)
	}
	var signalErr error
	select {
	case signalErr = <-probe.signalled:
	default:
		t.Fatal("detached survivor never reached identity signaller")
	}
	if signalErr == nil {
		if err != nil || !evidence.DrainKnown {
			t.Fatalf("native identity signal failed to drain: %v %+v", err, evidence)
		}
		if !found {
			// Successful teardown may retire the child. Independently verify its
			// absence rather than demanding a lifetime genealogy in Owned.
			rows, censusErr := (ExecutionProbe{}).Census(execproc.WithProcessCensusScope(ctx, execproc.ProcessCensusScope{Leader: observer.started, Owned: []execproc.ProcessIdentity{child}}))
			if censusErr != nil {
				t.Fatal(censusErr)
			}
			for _, row := range rows {
				if row.PID == child.PID && row.Birth == child.Birth {
					t.Fatalf("retired descendant still present: %+v", row)
				}
			}
		}
	} else if !found || evidence.DrainKnown || err == nil || !strings.HasPrefix(evidence.Reason, "owned process remains after join") || !strings.Contains(evidence.Reason, child.Birth) {
		t.Fatalf("native unsupported survivor not reported: %v %+v", err, evidence)
	}
}
