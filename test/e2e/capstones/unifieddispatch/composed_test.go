//go:build darwin || linux

package unifieddispatch

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/dispatch"
	"wefthq.dev/weft/internal/daemon/runcomposition"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func composedPool(t *testing.T, binaries tools, placement string) {
	f := newFixture(t, binaries, "30s")
	// Each composed invocation uses exactly the child environment of its shipped
	// counterpart, including private HOME/runtime and the warmed fake engine.
	for _, entry := range f.pub.ChildEnv {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			t.Setenv(key, value)
		}
	}
	native := e2eutil.NewNativeProvider(t, f.pub.Env.Root, filepath.Join(f.pub.Env.Root, "bin", "codex"), unifiedEngineEnv)
	record := newRecording()
	backend := &e2eutil.NativeWorker{Provider: native}
	reporter := &recordingWorker{NativeWorker: backend, record: record}
	assertReporterCapabilities(t, backend, reporter)
	provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{SourceRoot: f.pub.Env.Root, BaseDir: filepath.Join(f.pub.Runtime, "workspaces")})
	if err != nil {
		t.Fatal(err)
	}
	loop := worker.NewWorkerLoop(backend, reporter, backend, runcomposition.EngineFactoryFromRegistry(native.Engines), provisioner, native.Capabilities.Gates, worker.WorkerIdentity{WorkerID: "composed-worker", Engines: []string{"codex"}, MaxParallel: 2}, 2, 25*time.Millisecond, 50*time.Millisecond)
	native.Capabilities.ConfigurePool(loop)
	loop.SetTaskLocker(backend)
	loop.SetRunEventObserver(record.wrap)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- loop.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("native worker cleanup did not join")
		}
	})
	tasks := []string{f.task("composed first")}
	if placement == "pool" {
		tasks = append(tasks, f.task("composed concurrent second"))
		for _, task := range tasks {
			_, err = dispatch.NewService(native.Deps).Dispatch(t.Context(), dispatch.DispatchInput{Placement: "pool", EnqueueInput: dispatch.EnqueueInput{Root: f.pub.Env.Root, TaskID: task, Executor: "codex", Model: "fixture-model"}})
			if err != nil {
				t.Fatal(err)
			}
		}
	} else {
		release := e2eutil.ToolObject(t, f.pub.Env.MCP.CallTool("releases", map[string]any{"action": "create", "project_id": f.pub.Project, "name": "composed frontier"}))
		releaseID := e2eutil.StringField(t, release, "id")
		for _, args := range [][]string{{"tasks", "update", "--task-id", tasks[0], "--update-fields", fmt.Sprintf(`{"release_id":%q}`, releaseID)}, {"releases", "update", "--release-id", releaseID, "--status", "in_progress"}} {
			if out, err := f.pub.CLI(args...); err != nil {
				t.Fatalf("frontier: %v %s", err, out)
			}
		}
		producer, err := native.Producer(2)
		if err != nil {
			t.Fatal(err)
		}
		if err = producer.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	f.driveRecorded(record, len(tasks))
	for range tasks {
		select {
		case <-native.Terminals:
		case <-time.After(e2eutil.WorkerTerminalTimeout):
			t.Fatal("native Complete not reached")
		}
	}
	e2eutil.WorkerConcurrencyWait(t, "composed workspace cleanup not acknowledged", func() bool {
		for _, e := range f.barrier.Snapshot() {
			if _, err := os.Stat(e.CWD); !os.IsNotExist(err) {
				return false
			}
		}
		return true
	})
	cancel()
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
		done <- nil
	case <-time.After(10 * time.Second):
		t.Fatal("composed worker did not join")
	}
	record.seal(t)
	record.assert(t, len(tasks))
	for _, task := range tasks {
		f.assertGates(task)
	}
	if placement == "scheduler" {
		f.assertSchedulerOrigin(tasks[0])
	}
}
