package maintenance

import (
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestM0CompletedOperationTeardownIsPrompt(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	ctx, finish, err := StartHost(t.Context(), root, "request")
	if err != nil {
		t.Fatal(err)
	}
	release, err := EnterHost(ctx, root)
	if err != nil {
		t.Fatal(err)
	}
	// The operation is synchronously complete before teardown starts.
	if err := release(); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	result := make(chan error, 1)
	go func() { result <- finish() }()
	limit := execproc.CLIWaitDelay / 5
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("normal_teardown=%s shutdown_bound=%s", time.Since(started), execproc.CLIWaitDelay)
	case <-timer.C:
		err := <-result
		t.Fatalf("normal teardown stalled past %s: elapsed=%s result=%v", limit, time.Since(started), err)
	}
}
