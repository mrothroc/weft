//go:build darwin || linux

package builtins_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/executor/stdio"
	"wefthq.dev/weft/internal/procidentity"
)

func TestAdapterConfiguredTimeoutAllowsLongRun(t *testing.T)   { adapterDeadlineRoster(t, false) }
func TestAdapterConfiguredTimeoutStopsRun(t *testing.T)        { adapterDeadlineRoster(t, true) }
func TestAdapterConfiguredTimeoutStopsStandalone(t *testing.T) { adapterDeadlineRoster(t, true, false) }
func adapterDeadlineRoster(t *testing.T, stop bool, outcome ...bool) {
	t.Helper()
	standalone := len(outcome) > 0 && !outcome[0]
	for _, surface := range []builtins.Surface{builtins.SurfaceInProcess, builtins.SurfaceWorker} {
		for _, name := range []string{"codex", "pi", "opencode", "claude", "stdio"} {
			modes := []string{"ordinary"}
			if name == "codex" || name == "pi" {
				modes = append(modes, "fresh", "resume")
			}
			for _, mode := range modes {
				label := map[builtins.Surface]string{builtins.SurfaceInProcess: "inprocess", builtins.SurfaceWorker: "worker"}[surface] + "/" + name + "/" + mode
				t.Run(label, func(t *testing.T) {
					root, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					workspace := filepath.Join(root, "workspace")
					if err := os.Mkdir(workspace, 0700); err != nil {
						t.Fatal(err)
					}
					binary := filepath.Join(root, name)
					script := `#!/bin/sh
set -eu
DEADLINE_ROOT='` + strings.ReplaceAll(root, "'", "'\\''") + `'
DEADLINE_ADAPTER='` + name + `'
printf started > "$DEADLINE_ROOT/started"
while IFS= read -r line; do :; done
printf r > "$DEADLINE_ROOT/ready"
read release < "$DEADLINE_ROOT/release"
session=''
while [ "$#" -gt 0 ]; do
 if [ "$1" = --session ]; then session="$2"; shift; fi
 shift
done
if [ -n "$session" ]; then
 if [ ! -s "$session" ]; then printf '{"type":"session","version":3,"id":"native-pi","timestamp":"2026-10-20T00:00:00.000Z","cwd":"%s"}\n' "$PWD" > "$session"; fi
 printf '{"type":"model_change","provider":"fixture","modelId":"fixture"}\n' >> "$session"
fi
printf completed > "$DEADLINE_ROOT/completed"
case "$DEADLINE_ADAPTER" in
 codex) printf '%s\n' '{"type":"thread.started","thread_id":"native-codex"}' '{"type":"turn.completed"}';;
 claude) printf '%s\n' '{"type":"result","subtype":"success","result":"answer","is_error":false}';;
 stdio) printf '%s\n' '{"action":"complete","task_id":"fixture","evidence":[]}';;
 pi)
` + executortest.PiStreamScript(executortest.PiSuccess("answer")) + ` ;;
 *) printf answer;;
esac
`
					executortest.WriteFakeEngine(t, binary, script)
					t.Setenv("HOME", root)
					t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
					work, cap := 1500*time.Millisecond, 3*time.Second
					if surface == builtins.SurfaceWorker && (name == "pi" || name == "opencode") {
						work, cap = 7500*time.Millisecond, 12*time.Second
					}
					if stop {
						work, cap = 5*time.Second, 500*time.Millisecond
					}
					cfg := executor.ExecutorConfig{Name: name, Adapter: name, Model: "fixture", BinaryPath: binary, MaxConcurrent: 1}
					if mode != "ordinary" {
						directory, err := coreexecutor.RetainedSessionDirectory(root, "deadline-run")
						if err != nil {
							t.Fatal(err)
						}
						cfg.Invocation = &executor.InvocationSettings{Session: &executor.NativeSessionRequest{Directory: directory, Principal: "author", PortabilityScope: "scope", SourceRoot: root, RunID: "deadline-run"}}
					}
					registry := executor.NewExecutorRegistry()
					builtins.Register(registry, builtins.Options{Surface: surface, Verbosity: coreexecutor.VerbosityQuiet, LookPath: func(string) (string, error) { return binary, nil }})
					registry.RegisterAdapter("stdio", stdio.NewFactory())
					quest := &executor.Quest{Task: executor.TaskIdentity{ID: "fixture", Title: "fixture", Description: "fixture"}}
					execute := func(timeout, work time.Duration, stop bool) (bool, *coreexecutor.AffinitySession, error) {
						if standalone {
							raw, err := json.Marshal(map[string]int64{"ExecutionTimeout": int64(timeout)})
							if err != nil {
								return false, nil, err
							}
							if err := json.Unmarshal(raw, &cfg); err != nil {
								return false, nil, err
							}
						}
						if err := registry.LoadFromConfig([]executor.ExecutorConfig{cfg}); err != nil {
							return false, nil, err
						}
						adapter, err := registry.Create(name, "")
						if err != nil {
							return false, nil, err
						}
						ctx := deadlineControl(t, root, timeout, work, stop, false)
						cancel := func() {}
						if !standalone {
							ctx, cancel = coreexecutor.ExecutionAttemptContext(ctx, timeout)
						} else if _, ok := ctx.Deadline(); ok {
							t.Fatal("standalone caller must have no deadline")
						}
						defer cancel()
						observer := &deadlineObserver{done: make(chan execproc.ProcessEvidence, 1)}
						ctx = execproc.WithProcessObserver(ctx, observer)
						events, err := adapter.Execute(ctx, workspace, quest)
						if err != nil {
							return false, nil, err
						}
						complete := false
						var session *coreexecutor.AffinitySession
						for ev := range events {
							switch e := ev.(type) {
							case executor.CompleteEvent:
								complete = true
							case executor.NativeSessionEvent:
								s := e.Session
								session = &s
							case executor.FailedEvent:
								t.Logf("adapter failure: %s", e.Reason)
							}
						}
						evidence := <-observer.done
						if !evidence.Joined || !evidence.DrainKnown {
							t.Fatalf("process not proven stopped/joined: %+v", evidence)
						}
						return complete, session, ctx.Err()
					}
					if mode == "resume" {
						complete, session, err := execute(3*time.Second, 0, false)
						if err != nil || !complete || session == nil {
							t.Fatalf("resume bootstrap: complete=%v session=%+v err=%v", complete, session, err)
						}
						cfg.Invocation.Session.Resume = session
					}
					_ = os.Remove(filepath.Join(root, "started"))
					_ = os.Remove(filepath.Join(root, "completed"))

					if len(outcome) != 0 && outcome[0] {
						if err := registry.LoadFromConfig([]executor.ExecutorConfig{cfg}); err != nil {
							t.Fatal(err)
						}
						adapterTimeoutOutcome(t, deadlineControl(t, root, cap, work, stop, true), registry, name, workspace, quest, cap)
						assertDeadlineMarkers(t, root)
						return
					}
					complete, session, err := execute(cap, work, stop)
					if _, e := os.ReadFile(filepath.Join(root, "started")); e != nil {
						t.Fatalf("fake engine never started: %v", e)
					}
					if stop {
						if complete || (!standalone && err != context.DeadlineExceeded) || (standalone && err != nil) {
							t.Fatalf("configured deadline: complete=%v err=%v", complete, err)
						}
						assertDeadlineMarkers(t, root)
					} else {
						if err != nil || !complete {
							t.Fatalf("configured timeout %s must allow workload beyond old adapter cap: complete=%v err=%v", cap, complete, err)
						}
						if _, err := os.Stat(filepath.Join(root, "completed")); err != nil {
							t.Fatalf("released workload did not complete: %v", err)
						}
						if mode != "ordinary" && (session == nil || !strings.HasPrefix(session.SessionID, "native-")) {
							t.Fatalf("native evidence lost: %+v", session)
						}
					}
				})
			}
		}
	}
}

// deadlineControl advances only logical execution time, after the engine has
// written its started marker and rendezvoused on ready. The engine cannot
// complete until release is written; timeout tests never release it.
func deadlineControl(t *testing.T, root string, cap, work time.Duration, stop, nativeEvidence bool) context.Context {
	t.Helper()
	open := func(name string) *os.File {
		path := filepath.Join(root, name)
		// Resume bootstrap uses the same paths after the preceding run has joined.
		_ = os.Remove(path)
		if err := syscall.Mkfifo(path, 0600); err != nil {
			t.Fatal(err)
		}
		f, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = f.Close() })
		return f
	}
	ready, release := open("ready"), open("release")
	captured := make(chan struct{})
	var probe execproc.ProcessIdentityProbe = &deadlineProbe{captured: captured}
	if nativeEvidence {
		// Only the runtime outcome path retains native capture, census,
		// signalling and drain evidence. Direct runs and every bootstrap use
		// the single-shell fixture, independent of the native census budget.
		probe = &deadlineNativeProbe{captured: captured}
	}
	abort := make(chan struct{})
	type timer struct {
		duration time.Duration
		fired    chan struct{}
	}
	var mu sync.Mutex
	var timers []timer
	source := func(d time.Duration) <-chan struct{} {
		mu.Lock()
		defer mu.Unlock()
		fired := make(chan struct{})
		timers = append(timers, timer{d, fired})
		return fired
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		var b [1]byte
		if _, err := ready.Read(b[:]); err != nil {
			t.Errorf("engine readiness: %v", err)
			return
		}
		if b[0] != 'r' {
			return
		}
		select {
		case <-captured:
		case <-abort:
			return
		}
		mu.Lock()
		if len(timers) != 1 {
			t.Errorf("execution timers=%d, want exactly one", len(timers))
		}
		for _, timer := range timers {
			if timer.duration != cap {
				t.Errorf("configured timer=%s want %s", timer.duration, cap)
			}
			if stop || timer.duration <= work {
				close(timer.fired)
			}
		}
		missing := len(timers) == 0
		mu.Unlock()
		if !stop || missing {
			_, _ = release.Write([]byte("release\n"))
		}
	}()
	t.Cleanup(func() {
		// Closing a FIFO need not interrupt a blocked Read on every platform.
		// Wake the reader explicitly when execution refused before startup.
		close(abort)
		_, _ = ready.Write([]byte("x"))
		<-done
		_ = ready.Close()
	})
	return execproc.WithProcessIdentityProbe(execproc.WithTimeoutSource(t.Context(), source), probe)
}

func assertDeadlineMarkers(t *testing.T, root string) {
	t.Helper()
	if _, err := os.Stat(filepath.Join(root, "started")); err != nil {
		t.Fatalf("fake engine never started: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "completed")); !os.IsNotExist(err) {
		t.Fatal("expired process completed")
	}
}

// deadlineProbe covers this fixture's single shell process. The script uses
// builtins only and cannot spawn descendants. Census requires a positive kernel
// absence result, without scanning every unrelated process on the loaded host.
// Birth is fixture identity, not a claim about the native probe's birth decoder.
// A reused/live PID remains an obligation and can never produce a false drain.
type deadlineProbe struct {
	mu       sync.Mutex
	leader   execproc.ProcessIdentity
	captured chan struct{}
}

func (p *deadlineProbe) Capture(_ context.Context, pid int) (execproc.ProcessIdentity, error) {
	group, err := syscall.Getpgid(pid)
	if err != nil {
		return execproc.ProcessIdentity{}, err
	}
	if group != pid {
		return execproc.ProcessIdentity{}, fmt.Errorf("fixture does not own process group: pid=%d group=%d", pid, group)
	}
	p.mu.Lock()
	p.leader = execproc.ProcessIdentity{PID: pid, ParentPID: os.Getpid(), Group: group, Birth: "deadline-fixture"}
	leader := p.leader
	p.mu.Unlock()
	close(p.captured)
	return leader, nil
}

func (p *deadlineProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	p.mu.Lock()
	leader := p.leader
	p.mu.Unlock()
	if err := syscall.Kill(leader.PID, 0); err == syscall.ESRCH {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return []execproc.ProcessIdentity{leader}, nil
}

// deadlineNativeProbe keeps native capture, instance-bound signalling and
// absence (embedded), but answers Census for the fixture's single shell from
// the kernel, like deadlineProbe. A native census walks the whole host process
// table; on a loaded host that walk can outlast the execution cleanup budget,
// which correctly reports the drain as unproven and turns an execution timeout
// into infrastructure_error. That is the product's no-presumed-death rule, not
// the behaviour this outcome test pins, so the census must not depend on host
// load. The fixture cannot spawn descendants, so the leader is the whole tree.
type deadlineNativeProbe struct {
	procidentity.ExecutionProbe
	captured chan struct{}
	mu       sync.Mutex
	leader   execproc.ProcessIdentity
}

func (p *deadlineNativeProbe) Capture(ctx context.Context, pid int) (execproc.ProcessIdentity, error) {
	leader, err := p.ExecutionProbe.Capture(ctx, pid)
	if err == nil {
		p.mu.Lock()
		p.leader = leader
		p.mu.Unlock()
		close(p.captured)
	}
	return leader, err
}

// Census reports the captured native leader while the kernel still has its
// PID, and absence only on a definitive ESRCH; any other error is no proof.
func (p *deadlineNativeProbe) Census(context.Context) ([]execproc.ProcessIdentity, error) {
	p.mu.Lock()
	leader := p.leader
	p.mu.Unlock()
	if leader.PID <= 1 {
		return nil, fmt.Errorf("fixture leader not captured")
	}
	if err := syscall.Kill(leader.PID, 0); err == syscall.ESRCH {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	return []execproc.ProcessIdentity{leader}, nil
}
