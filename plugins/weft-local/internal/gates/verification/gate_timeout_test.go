//go:build darwin || linux

package verification

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

// The subprocess chain closes inherited output so a broken cancellation path
// returns immediately with a live descendant instead of hanging the test.
func TestGateTimeoutTreeHelper(t *testing.T) {
	if len(os.Args) < 3 || os.Args[len(os.Args)-2] != "gate-tree" {
		return
	}
	depth, err := strconv.Atoi(os.Args[len(os.Args)-1])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fmt.Sprintf("pid%d", depth), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		t.Fatal(err)
	}
	if depth == 0 {
		// Bound even a broken fixture if a readiness assertion fails.
		<-time.After(15 * time.Second)
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestGateTimeoutTreeHelper$", "--", "gate-tree", strconv.Itoa(depth-1))
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}

func TestGateTimeoutTerminatesProcessTree(t *testing.T) {
	for _, kind := range []string{"build_or_ordered", "candidate_or_base", "command_limit"} {
		t.Run(kind, func(t *testing.T) { assertProcessTreeTimeout(t, kind) })
	}
}
func assertProcessTreeTimeout(t *testing.T, kind string) {
	dir := t.TempDir()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fire := make(chan struct{})
	ctx, stop := execproc.TimeoutContext(t.Context(), time.Minute, func(time.Duration) <-chan struct{} { return fire })
	defer stop()
	finished := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		defer close(finished)
		args := []string{"-test.run=^TestGateTimeoutTreeHelper$", "--", "gate-tree", "2"}
		if kind != "build_or_ordered" {
			parent := ctx
			if kind == "command_limit" {
				parent = execproc.WithTimeoutSource(t.Context(), func(time.Duration) <-chan struct{} { return fire })
			}
			raw, _ := (&BuildTestGate{}).runTestProcess(parent, dir, commandTimeout, nil, self, args)
			if kind == "command_limit" && (raw.Class != execproc.Timeout || parent.Err() != nil) {
				t.Errorf("test timeout: %+v", raw)
			}
			done <- raw.Err
			return
		}
		_, _, res := executeCommand(ctx, dir, commandTimeout, nil, self, args...)
		done <- res.RunErr
	}()
	var pids []int
	defer func() {
		select {
		case <-fire:
		default:
			close(fire)
		}
		<-finished
		for _, pid := range pids {
			if pg, err := syscall.Getpgid(pid); err == nil && pg == pids[0] {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	}()
	until := time.Now().Add(10 * time.Second)
	for i := 2; i >= 0; i-- {
		for {
			data, _ := os.ReadFile(filepath.Join(dir, fmt.Sprintf("pid%d", i)))
			if pid, err := strconv.Atoi(string(data)); err == nil && pid > 1 {
				pids = append(pids, pid)
				break
			}
			select {
			case err := <-done:
				t.Fatalf("fixture exited before readiness: %v", err)
			case <-time.After(5 * time.Millisecond):
			}
			if time.Now().After(until) {
				t.Fatal("tree did not start")
			}
		}
	}
	close(fire)
	if err := <-done; err == nil || kind != "command_limit" && ctx.Err() != context.DeadlineExceeded {
		t.Fatalf("gate did not expire: %v, %v", err, ctx.Err())
	}
	for depth, pid := range pids {
		limit := time.Now().Add(time.Second)
		for syscall.Kill(pid, 0) == nil && time.Now().Before(limit) {
			time.Sleep(5 * time.Millisecond)
		}
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Errorf("process at depth %d (pid %d) still present after timeout: %v", depth, pid, err)
		}
	}
}

func TestGateInactivityLimitFiresOnStalledOutput(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root, base := selectionRepo(t)
	writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst New = true\n")
	writeFile(t, filepath.Join(root, "quiet"), "#!/bin/sh\nprintf 'ready\\n'\nexec sleep 10\n")
	writeFile(t, filepath.Join(root, workflowPolicyPath), commandPolicyWorkflow+"verification: {go_test: [./quiet], test_timeout: 15m}\n")
	g := BuildTestGate{testRunner: func(ctx context.Context, s execproc.Spec) execproc.Result {
		alarm := make(timeoutOnOutput)
		s.StdoutTee = alarm
		s.TimeoutSource = func(d time.Duration) <-chan struct{} {
			if d != 15*time.Minute {
				t.Fatalf("armed %s", d)
			}
			return alarm
		}
		r := execproc.Run(ctx, s)
		if r.Class != execproc.Timeout || r.Stdout != "ready\n" || ctx.Err() != nil {
			t.Fatalf("command did not stall under live parent: %+v", r)
		}
		return r
	}}
	got, err := g.Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
	if err != nil || !got.Blocked || got.CheckSucceeded || len(got.Findings) != 1 || !strings.Contains(got.Findings[0].Message, "./quiet -timeout=14m0s -count=1 -v ./changed") || !strings.Contains(got.Findings[0].Message, "15m") {
		t.Fatalf("want rejection with command and limit, got %+v, %v", got, err)
	}
}
