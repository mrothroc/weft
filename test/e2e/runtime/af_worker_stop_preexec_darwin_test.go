//go:build darwin

package runtime

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAFWorkerStopCapturesNativePreExecDescendant(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	gate, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Close() }()
	defer func() { _ = release.Close() }()

	// The parent reports the fork PID. The child can only exec after a line
	// arrives on fd 3. Cleanup closes the pipe so the shell can reap it.
	cmd := exec.CommandContext(ctx, "/bin/bash", "--noprofile", "--norc", "-c", `
		( if IFS= read -r go_ahead <&3; then exec /usr/bin/true; fi ) 1>&- &
		child=$!
		printf '%s\n' "$child"
		wait "$child"
	`)
	cmd.Env = []string{"PATH=/usr/bin:/bin"}
	cmd.ExtraFiles = []*os.File{gate}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdout.Close() }()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = release.Close()
		if err := cmd.Wait(); err != nil {
			t.Errorf("reap fork fixture: %v", err)
		}
	}()
	_ = gate.Close()

	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		t.Fatalf("read fork PID: %v", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil || pid <= 1 {
		t.Fatalf("invalid fork PID %q", line)
	}

	identities := afCaptureDescendantIdentities(t, []int{pid})
	if identities[pid].StartedAt.IsZero() {
		t.Fatalf("live pre-exec descendant %d was not tracked", pid)
	}
}
