package daemoncontract_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/plugins/weft-local/internal/gitland"
)

func TestGitLandCancelledRebase(t *testing.T) {
	f := newGitLandFixture(t, true)
	request := f.prepareRequest()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	rebaseStarted := filepath.Join(bin, "rebase-started")
	t.Setenv("LAND_TEST_REAL_GIT", realGit)
	t.Setenv("LAND_TEST_REBASE_STARTED", rebaseStarted)
	// Pause a real conflicted rebase with its in-progress state still on disk.
	// The wrapper is replaced by sleep so cancellation does not leave a child.
	const script = `#!/bin/sh
for arg do
    if [ "$arg" = --onto ]; then
        "$LAND_TEST_REAL_GIT" "$@" || {
            : > "$LAND_TEST_REBASE_STARTED"
            exec sleep 30
        }
        exit
    fi
done
exec "$LAND_TEST_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	witness := make(chan bool, 1)
	go func() {
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				witness <- false
				return
			case <-ticker.C:
				if _, err := os.Stat(rebaseStarted); err == nil {
					cancel()
					witness <- true
					return
				}
			}
		}
	}()
	provider := gitland.New(f.root, runtimepath.Capture())
	_, err = provider.Prepare(ctx, request)
	cancel()
	if !<-witness || err == nil {
		t.Fatalf("expected to cancel a started rebase, got %v", err)
	}
	if got := f.targetBefore(); got != request.ExpectedTargetOID {
		t.Errorf("cancelled rebase changed target to %s", got)
	}
	f.assertCheckout()
}
