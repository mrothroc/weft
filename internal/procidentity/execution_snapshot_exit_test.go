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
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type exitScopeSource struct {
	scopes chan execproc.ProcessCensusScope
}

func (s exitScopeSource) Snapshot(ctx context.Context, scopes []execproc.ProcessCensusScope) (execproc.ProcessCensusSnapshot, error) {
	for _, scope := range scopes {
		select {
		case s.scopes <- scope:
		default:
		}
	}
	return (nativeCensusSource{}).Snapshot(ctx, scopes)
}

type exitScopeProbe struct {
	ExecutionProbe
	sampler *execproc.ProcessCensusSampler
}

func (p exitScopeProbe) ProcessCensusSampler() *execproc.ProcessCensusSampler { return p.sampler }

func TestSharedCensusCapturedChildExitsBeforeJoin(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	pipe := func() (*os.File, *os.File) {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
		return r, w
	}
	input, commands := pipe()
	childInput, childRelease := pipe()
	ready, readyWriter := pipe()
	script := `cat <&3 >/dev/null & child=$!; printf '%s\n' "$child" >&4; IFS= read -r reap; wait "$child"; printf 'reaped\n' >&4; IFS= read -r finish`
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	cmd.Stdin = input
	cmd.ExtraFiles = []*os.File{childInput, readyWriter}
	execproc.ConfigureCommand(cmd)
	source := exitScopeSource{scopes: make(chan execproc.ProcessCensusScope, 32)}
	observer := &captureObserver{}
	probe := exitScopeProbe{sampler: execproc.NewProcessCensusSampler(source)}
	if err := execproc.StartObserved(execproc.WithProcessIdentityProbe(execproc.WithProcessObserver(ctx, observer), probe), cmd); err != nil {
		t.Fatal(err)
	}
	joined := false
	t.Cleanup(func() {
		if !joined {
			cancel()
			_ = execproc.WaitObserved(ctx, cmd)
		}
	})
	if err := ready.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(ready)
	line, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || pid <= 1 {
		t.Fatalf("child pid %q: %v", line, err)
	}
	await := func(owned bool) execproc.ProcessIdentity {
		t.Helper()
		for {
			select {
			case scope := <-source.scopes:
				var found execproc.ProcessIdentity
				for _, id := range scope.Owned {
					if id.PID == pid {
						found = id
					}
				}
				if (found.Birth != "") == owned {
					return found
				}
			case <-ctx.Done():
				t.Fatal("owned scope acknowledgement:", ctx.Err())
				return execproc.ProcessIdentity{}
			}
		}
	}
	child := await(true)
	if err := childRelease.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(commands, "reap"); err != nil {
		t.Fatal(err)
	}
	if line, err := reader.ReadString('\n'); err != nil || line != "reaped\n" {
		t.Fatalf("reap barrier: %q %v", line, err)
	}
	// A scope without the previously captured identity acknowledges that a
	// subsequent complete snapshot accepted its absence while the leader lived.
	_ = await(false)
	if _, err := fmt.Fprintln(commands, "finish"); err != nil {
		t.Fatal(err)
	}
	err = execproc.WaitObserved(ctx, cmd)
	joined = true
	if err != nil || !observer.finished.Joined || !observer.finished.DrainKnown || len(observer.finished.Owned) != 1 {
		t.Fatalf("independent post-join drain: %v %+v", err, observer.finished)
	}
	t.Logf("captured child pid=%d birth=%s; reaped and retired before leader join; independent drain confirmed", pid, child.Birth)
}
