//go:build darwin || linux

package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/gate"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon"
)

type policyRootEngine struct{ roots chan string }

func (e policyRootEngine) Execute(_ context.Context, _ executor.TaskLease, ws *executor.Workspace) (gate.StageOutput, error) {
	e.roots <- ws.RootDir
	return gate.StageOutput{Data: "workspace observed"}, nil
}

func TestWorkerWorkspacePolicyExecution(t *testing.T) {
	for _, policy := range []string{daemon.WorkspacePolicyShared, daemon.WorkspacePolicyWorktree, daemon.WorkspacePolicyDedicated} {
		t.Run(policy, func(t *testing.T) {
			root := committedRuntimeSource(t)
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "runtime"))
			cfg := inventoryWorkerConfig()
			cfg.WorkspacePolicy = policy
			cfg.Executors[0].MaxConcurrent = 3
			if policy == daemon.WorkspacePolicyDedicated {
				cfg.MaxConcurrent, cfg.Executors[0].MaxConcurrent = 1, 1
			}
			capacityLookup(t, cfg.Executors[0].Adapter)
			setup, err := prepareWorkerExecution(t.Context(), cfg, root, "execution-fixture", executor.VerbosityQuiet)
			if err != nil {
				t.Fatal(err)
			}
			if setup.identity.MaxParallel != cfg.MaxConcurrent {
				t.Fatalf("prepared capacity = %d, want %d", setup.identity.MaxParallel, cfg.MaxConcurrent)
			}
			backend := &inventoryLeaseBackend{completed: make(chan string, 3), failures: make(chan string, 3)}
			engine := policyRootEngine{roots: make(chan string, 3)}
			loop := worker.NewWorkerLoop(backend, backend, backend, func(string) (executor.RuntimeEngine, error) {
				return engine, nil
			}, setup.provisioner, nil, setup.identity, setup.identity.MaxParallel, time.Millisecond, time.Millisecond)
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			done := make(chan error, 1)
			go func() { done <- loop.Run(ctx) }()
			t.Cleanup(func() {
				cancel()
				if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
					t.Error(err)
				}
			})
			seen := make(map[string]bool)
			for range 3 {
				select {
				case executionRoot := <-engine.roots:
					if (executionRoot == root) != (policy == daemon.WorkspacePolicyDedicated) {
						t.Fatalf("engine used wrong root %q for %s", executionRoot, policy)
					}
					if seen[executionRoot] && policy != daemon.WorkspacePolicyDedicated {
						t.Fatal("managed leases executed in the same root")
					}
					seen[executionRoot] = true
				case failure := <-backend.failures:
					t.Fatal(failure)
				case <-ctx.Done():
					t.Fatal("worker did not execute three leases")
				}
			}
			for range 3 {
				select {
				case <-backend.completed:
				case failure := <-backend.failures:
					t.Fatal(failure)
				case <-ctx.Done():
					t.Fatal("worker did not complete three leases")
				}
			}
			if _, err := os.Stat(root); err != nil {
				t.Fatalf("worker removed project root: %v", err)
			}
			if status := cliWorkspaceGit(t, root, "status", "--porcelain"); status != "" {
				t.Fatalf("worker changed source: %s", status)
			}
		})
	}
}
