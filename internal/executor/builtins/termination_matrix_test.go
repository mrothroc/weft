//go:build darwin || linux

package builtins_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
	"wefthq.dev/weft/core/execproc"
	coreexecutor "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/internal/executor"
	"wefthq.dev/weft/internal/executor/builtins"
	"wefthq.dev/weft/internal/executor/executortest"
)

func TestRegisteredTerminationMatrix(t *testing.T) {
	for _, surface := range []builtins.Surface{builtins.SurfaceInProcess, builtins.SurfaceWorker} {
		for _, resolved := range []bool{false, true} {
			for _, original := range builtins.DefaultExecutorConfigs() {
				t.Run(fmt.Sprintf("%d/%s/resolved=%v", surface, original.Name, resolved), func(t *testing.T) {
					ready, source := matrixReadiness(t)
					binary := filepath.Join(t.TempDir(), "engine")
					script := "#!/bin/sh\ntrap '' TERM\n" + ready
					executortest.WriteFakeEngine(t, binary, script)
					registry := executor.NewExecutorRegistry()
					builtins.Register(registry, builtins.Options{Surface: surface, LookPath: func(string) (string, error) { return binary, nil }})
					cfg := original
					cfg.BinaryPath = binary
					if err := registry.LoadFromConfig([]executor.ExecutorConfig{cfg}); err != nil {
						t.Fatal(err)
					}
					engine, err := runcomposition.EngineFactoryFromRegistry(registry)(cfg.Name)
					if err != nil {
						t.Fatal(err)
					}
					lease := coreexecutor.TaskLease{TaskID: "fixture", RequiredEngine: cfg.Name, TaskSpec: []byte(`{"task":{"id":"fixture"}}`)}
					if resolved {
						root, err := filepath.EvalSymlinks(t.TempDir())
						if err != nil {
							t.Fatal(err)
						}
						dir, err := coreexecutor.RetainedSessionDirectory(root, "fixture-run")
						if err != nil {
							t.Fatal(err)
						}
						lease.StageExecution = &coreexecutor.StageExecution{Engine: cfg.Name, Adapter: cfg.Adapter, Model: "model-a", ExecutionTimeout: time.Hour, Session: &coreexecutor.StageSession{SourceRoot: root, RunID: "fixture-run", Directory: dir, Principal: "fixture", PortabilityScope: "fixture"}}
					}
					parent := coreexecutor.WithAttemptDrain(t.Context())
					ctx, release := coreexecutor.ExecutionAttemptContext(execproc.WithTimeoutSource(parent, source), time.Hour)
					defer release()
					done := make(chan error, 1)
					go func() {
						_, err := coreexecutor.ExecuteObserved(parent, ctx, engine, lease, &coreexecutor.Workspace{RootDir: t.TempDir()}, coreexecutor.ExternalEffectInvocation{})
						done <- err
					}()
					select {
					case err := <-done:
						if ctx.Err() != context.DeadlineExceeded {
							t.Fatalf("recipe never reached timed-out process: %v", err)
						}
					case <-time.After(8 * time.Second):
						t.Error("registered engine did not stop/join")
						select {
						case <-done:
						case <-time.After(15 * time.Second):
							t.Fatal("fixture cleanup failed")
						}
					}
					if coreexecutor.AttemptDrainFromContext(parent).Unknown() {
						t.Fatal("registered recipe did not deliver positive process census")
					}
				})
			}
		}
	}
}
func matrixReadiness(t *testing.T) (string, func(time.Duration) <-chan struct{}) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ready")
	done := make(chan struct{})
	fired := make(chan struct{})
	stop := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if _, err := os.Stat(path); err == nil {
					close(fired)
					return
				}
			}
		}
	}()
	t.Cleanup(func() { close(stop); <-done })
	return fmt.Sprintf("printf ready > %q\nwhile :; do sleep 1; done\n", path), func(time.Duration) <-chan struct{} { return fired }
}
