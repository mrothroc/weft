package worker

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	coreworker "wefthq.dev/weft/core/worker"
)

// TestRetainedWorkspaceIsRemovedWithPrivateTmpdir drives a gate rejection, which
// production deliberately keeps as a retained workspace for operator recovery,
// through a TMPDIR that lives under this test's temp root. Once the subtest's
// cleanups run, no weft-ws-* directory may survive in that TMPDIR: a test that
// owns its TMPDIR must not leave the retained workspace for the shared system
// temp directory to accumulate.
func TestRetainedWorkspaceIsRemovedWithPrivateTmpdir(t *testing.T) {
	root := t.TempDir()
	tmp := filepath.Join(root, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		t.Fatalf("mkdir private TMPDIR: %v", err)
	}

	sawWorkspace := false
	t.Run("rejected-run", func(t *testing.T) {
		t.Setenv("TMPDIR", tmp)
		// Windows resolves os.TempDir from TMP and TEMP, not TMPDIR.
		t.Setenv("TMP", tmp)
		t.Setenv("TEMP", tmp)

		spec, _ := json.Marshal(map[string]string{"title": "retained-workspace"})
		backend := &e2eBackend{
			registerResp: coreworker.RegisterResponse{
				WorkerID:          "retained-workspace-worker",
				Accepted:          true,
				HeartbeatInterval: 100 * time.Millisecond,
			},
			heartbeatResp: coreworker.HeartbeatResponse{OK: true},
			leases: []*executor.TaskLease{
				{Run: fixtureRun("retained-workspace-lease", "1"), LeaseGeneration: "1",
					LeaseToken:     "retained-workspace-lease",
					TaskID:         "retained-workspace-task",
					TaskSpec:       spec,
					RequiredEngine: "test-engine",
					Contract: executor.TaskContract{
						ExecutionTimeout: 30 * time.Second,
						RevisionBudget:   1,
						GateNames:        []string{"quality-gate"},
					},
				},
			},
			doneCh: make(chan struct{}),
		}

		factory := func(_ string) (executor.RuntimeEngine, error) {
			return &e2eEngine{output: gate.StageOutput{
				Stage: "execute",
				Data:  "output that will be rejected",
			}}, nil
		}

		identity := coreworker.WorkerIdentity{
			WorkerID:    "retained-workspace-worker",
			Engines:     []string{"test-engine"},
			MaxParallel: 1,
			Version:     "1.0.0",
		}

		loop := newTestWorkerLoop(
			backend, backend, backend, factory,
			trackingTmpdirProvisioner(t), &rejectingGateRunner{},
			identity, 1, 10*time.Millisecond, 50*time.Millisecond,
		)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		done := make(chan error, 1)
		go func() { done <- loop.Run(ctx) }()

		select {
		case <-backend.doneCh:
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for gate rejection escalation")
		}
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("Run returned error: %v", err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("Run did not return after cancel")
		}

		entries, err := os.ReadDir(tmp)
		if err != nil {
			t.Fatalf("read private TMPDIR: %v", err)
		}
		for _, entry := range entries {
			if strings.HasPrefix(entry.Name(), "weft-ws-") {
				sawWorkspace = true
			}
		}
	})

	if !sawWorkspace {
		t.Fatal("the rejected run retained no workspace; the regression did not exercise retention")
	}

	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatalf("read private TMPDIR after cleanup: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "weft-ws-") {
			t.Errorf("retained workspace %q survived the test's cleanups", entry.Name())
		}
	}
}
