//go:build unix

package worker

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
)

// countRemoteReads puts a git wrapper first on PATH that counts each `ls-remote`,
// which is how the external-effect baseline and post-attempt observation read
// remote refs, and returns the current count.
func countRemoteReads(t *testing.T) func() int {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf("#!/bin/sh\nfor a in \"$@\"; do\n  if [ \"$a\" = ls-remote ]; then : > '%s/read.'$$; break; fi\ndone\nexec '%s' \"$@\"\n", dir, real)
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	return func() int {
		matches, err := filepath.Glob(filepath.Join(dir, "read.*"))
		if err != nil {
			t.Fatal(err)
		}
		return len(matches)
	}
}

// The workflow runner's execution_timeout starts at the engine launch, after
// the attempt's external-effect baseline has read the remote refs.
func TestWorkflowExecutionTimeoutStartsAtEngineLaunch(t *testing.T) {
	reads := countRemoteReads(t)
	f := newTrustWorkspace(t, false)
	remote := filepath.Join(t.TempDir(), "remote.git")
	trustGit(t, f.repo, "init", "--bare", "-q", remote)
	trustGit(t, f.repo, "remote", "add", "origin", remote)
	f.lease.Contract.ExecutionTimeout = time.Hour
	var mu sync.Mutex
	var armed, launched []int
	source := func(time.Duration) <-chan struct{} {
		mu.Lock()
		defer mu.Unlock()
		armed = append(armed, reads())
		return make(chan struct{})
	}
	engine := capacityEffectEngine(func(context.Context, *executor.Workspace) (gate.StageOutput, error) {
		mu.Lock()
		defer mu.Unlock()
		launched = append(launched, reads())
		return gate.StageOutput{Data: "done"}, nil
	})
	runner := NewWorkflowRunner(new(wfMockBackend), func(string) (executor.RuntimeEngine, error) { return engine, nil }, f.provider, nil)
	runner.SetCheckpointStore(newCPMockCheckpointStore())
	_ = runner.RunWorkflow(execproc.WithTimeoutSource(withTrustFixtureGrant(t.Context(), f.lease), source), f.lease)
	mu.Lock()
	defer mu.Unlock()
	if len(launched) == 0 || len(armed) != len(launched) {
		t.Fatalf("launches=%v arms=%v, want one timer per engine launch", launched, armed)
	}
	for i := range armed {
		if armed[i] < 1 || armed[i] != launched[i] {
			t.Fatalf("remote-ref reads at timer start=%v, at engine launch=%v: the timer must start at the launch, after the baseline", armed, launched)
		}
	}
}
