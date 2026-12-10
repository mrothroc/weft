//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/pluginruntime/storageclient"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/daemon"
)

type schedulerHolder interface{ SchedulerHolder() (string, string) }

func schedulerTestRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}
func schedulerCommand(ctx context.Context) *cobra.Command {
	c := &cobra.Command{}
	c.SetContext(ctx)
	return c
}

func TestSchedulerStart_SecondHostRefused(t *testing.T) {
	root := schedulerTestRoot(t)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_HOME", t.TempDir())
	t.Setenv("WEFT_DB", filepath.Join(root, ".weft", "sdlc.db"))
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	old := DaemonRunner
	defer func() { DaemonRunner = old }()
	started := make(chan struct{})
	var calls atomic.Int32
	DaemonRunner = func(ctx context.Context, _ *daemon.Config, _ string, inputs runtimepath.Inputs) error {
		if calls.Add(1) == 1 {
			close(started)
			<-ctx.Done()
		}
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runSchedulerMode(schedulerCommand(ctx), daemon.DefaultConfig(), root, captureFixtureInputs().Inputs)
	}()
	select {
	case <-started:
	case err := <-done:
		t.Fatalf("first scheduler: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("first scheduler not ready")
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	before, err := os.ReadFile(filepath.Join(root, ".weft", "daemon.pid"))
	if err != nil {
		t.Fatal(err)
	}
	err = runSchedulerMode(schedulerCommand(t.Context()), daemon.DefaultConfig(), root, captureFixtureInputs().Inputs)
	var holder schedulerHolder
	if err == nil || !errors.As(err, &holder) {
		t.Fatalf("second scheduler must return typed holder refusal, got %v", err)
	}
	pid, lock := holder.SchedulerHolder()
	if pid != filepath.Join(root, ".weft", "daemon.pid") || lock == "" || !strings.Contains(err.Error(), pid) || !strings.Contains(err.Error(), lock) {
		t.Fatalf("missing holder paths: %v", err)
	}
	after, err := os.ReadFile(pid)
	if err != nil || string(after) != string(before) || calls.Load() != 1 {
		t.Fatalf("losing scheduler altered holder: pid=%s err=%v calls=%d", after, err, calls.Load())
	}
}

func isolateScheduler(t *testing.T) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_API_URL", "")
}

func testSchedulerPair(t *testing.T, sameRoot, sameStore bool, alias ...bool) {
	t.Helper()
	isolateScheduler(t)
	rootA, rootB := schedulerTestRoot(t), schedulerTestRoot(t)
	if sameRoot {
		rootB = rootA
	}
	storeA, storeB := filepath.Join(t.TempDir(), "a.db"), filepath.Join(t.TempDir(), "b.db")
	if sameStore {
		storeB = storeA
		if len(alias) > 0 && alias[0] {
			storeB = filepath.Join(t.TempDir(), "alias.db")
			if err := os.Symlink(storeA, storeB); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Setenv("WEFT_DB", storeA)
	a, err := prepareSchedulerRuntime(rootA, captureFixtureInputs().Inputs)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_DB", storeB)
	b, err := prepareSchedulerRuntime(rootB, captureFixtureInputs().Inputs)
	if err != nil {
		_ = a.manager.Close()
		t.Fatal(err)
	}
	old := DaemonRunner
	defer func() { DaemonRunner = old }()
	var calls atomic.Int32
	ready := make(chan struct{})
	DaemonRunner = func(ctx context.Context, _ *daemon.Config, _ string, inputs runtimepath.Inputs) error {
		if calls.Add(1) == 1 {
			close(ready)
			<-ctx.Done()
		}
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runPreparedScheduler(schedulerCommand(ctx), daemon.DefaultConfig(), rootA, a) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("holder failed: %v", err)
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	before, err := os.ReadFile(filepath.Join(a.root, ".weft", "daemon.pid"))
	if err != nil {
		t.Fatal(err)
	}
	err = runPreparedScheduler(schedulerCommand(t.Context()), daemon.DefaultConfig(), rootB, b)
	if !sameRoot && !sameStore {
		if err != nil || calls.Load() != 2 {
			t.Fatalf("independent schedulers: %v calls=%d", err, calls.Load())
		}
		return
	}
	var running *SchedulerAlreadyRunningError
	if !errors.As(err, &running) {
		t.Fatalf("second scheduler admitted: %v", err)
	}
	wantLock := filepath.Join(a.root, ".weft", "daemon.lock")
	if !sameRoot {
		wantLock = a.storePath + ".scheduler.lock"
	}
	if running.PIDFile != filepath.Join(a.root, ".weft", "daemon.pid") || running.LockPath != wantLock {
		t.Fatalf("wrong holder identity: %+v want lock %s", running, wantLock)
	}
	after, err := os.ReadFile(running.PIDFile)
	if err != nil || string(after) != string(before) || calls.Load() != 1 {
		t.Fatalf("loser changed PID/entered runtime: %s %v calls=%d", after, err, calls.Load())
	}
}
func TestSchedulerStart_TwoRootsOneStoreRefused(t *testing.T) {
	t.Run("direct", func(t *testing.T) { testSchedulerPair(t, false, true) })
	t.Run("alias", func(t *testing.T) { testSchedulerPair(t, false, true, true) })
}
func TestSchedulerStart_OneRootTwoStoresRefused(t *testing.T) { testSchedulerPair(t, true, false) }
func TestSchedulerStart_IndependentStores(t *testing.T)       { testSchedulerPair(t, false, false) }

func TestSchedulerStart_StoreResolutionChangedRefused(t *testing.T) {
	isolateScheduler(t)
	rootA, rootB := schedulerTestRoot(t), schedulerTestRoot(t)
	dir := t.TempDir()
	alias, real := filepath.Join(dir, "alias.db"), filepath.Join(dir, "real.db")
	t.Setenv("WEFT_DB", alias)
	a, err := prepareSchedulerRuntime(rootA, captureFixtureInputs().Inputs)
	if err != nil {
		t.Fatal(err)
	}
	// The production opener is still lazy when the missing leaf changes meaning.
	if _, err = os.Stat(alias); !os.IsNotExist(err) {
		t.Fatalf("preparation materialized store: %v", err)
	}
	if err = os.Symlink(real, alias); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_DB", real)
	b, err := prepareSchedulerRuntime(rootB, captureFixtureInputs().Inputs)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := storageclient.New(b.router).Send(t.Context(), "create", map[string]any{"entity": "projects", "body": map[string]string{"name": "real target"}}); err != nil {
		t.Fatal(err)
	}
	old := DaemonRunner
	defer func() { DaemonRunner = old }()
	ready := make(chan struct{})
	var calls atomic.Int32
	DaemonRunner = func(ctx context.Context, _ *daemon.Config, _ string, inputs runtimepath.Inputs) error {
		if calls.Add(1) == 1 {
			close(ready)
			<-ctx.Done()
		}
		return nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- runPreparedScheduler(schedulerCommand(ctx), daemon.DefaultConfig(), rootB, b) }()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("real-store scheduler failed: %v", err)
	}
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	if err = runPreparedScheduler(schedulerCommand(t.Context()), daemon.DefaultConfig(), rootA, a); err == nil || !strings.Contains(err.Error(), "resolution changed") {
		t.Fatalf("changed alias admitted under a different lock: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("changed alias reached scheduling: calls=%d", calls.Load())
	}
	if _, err = os.Stat(filepath.Join(a.root, ".weft", "daemon.pid")); !os.IsNotExist(err) {
		t.Fatal("refused alias published a PID")
	}
}

func TestSchedulerStart_UnsafeLockFilesRefused(t *testing.T) {
	for _, leaf := range []string{"daemon.lock", "daemon.lock.guard"} {
		t.Run(leaf, func(t *testing.T) {
			root := schedulerTestRoot(t)
			path := filepath.Join(root, ".weft", leaf)
			target := filepath.Join(root, "database.db")
			if err := os.WriteFile(target, []byte("do not truncate"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			if held, err := acquireSchedulerLock(t.Context(), filepath.Join(root, ".weft", "daemon.lock"), filepath.Join(root, ".weft", "daemon.pid")); err == nil {
				held.close()
				t.Fatal("unsafe symlink lock accepted")
			}
			data, err := os.ReadFile(target)
			if err != nil || string(data) != "do not truncate" {
				t.Fatalf("symlink target damaged: %q %v", data, err)
			}
		})
	}
}

// schedulerAcquisitionContext observes the existing cancellation check in the
// busy guard loop. Earlier maintenance checks also call Done, so only signal
// after the scheduler has published metadata into its first lifetime lock.
// The test keeps the second guard locked until it receives this event.
type schedulerAcquisitionContext struct {
	context.Context
	path    string
	reached chan struct{}
	once    sync.Once
}

func (c *schedulerAcquisitionContext) Done() <-chan struct{} {
	if info, err := os.Stat(c.path); err == nil && info.Size() > 0 {
		c.once.Do(func() { close(c.reached) })
	}
	return c.Context.Done()
}

func TestSchedulerStart_ReplacedLockRefused(t *testing.T) {
	isolateScheduler(t)
	root := schedulerTestRoot(t)
	store := filepath.Join(root, "z-store.db")
	t.Setenv("WEFT_DB", store)
	prepared, err := prepareSchedulerRuntime(root, captureFixtureInputs().Inputs)
	if err != nil {
		t.Fatal(err)
	}
	// Root ownership sorts first. Hold the second gate so startup pauses with
	// its first lifetime inode held, before final admission validation.
	gate, err := openSchedulerLockFile(prepared.storePath + ".scheduler.lock.guard")
	if err != nil {
		t.Fatal(err)
	}
	if err = trySchedulerFileLock(gate); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Close() }()
	old := DaemonRunner
	defer func() { DaemonRunner = old }()
	var calls atomic.Int32
	DaemonRunner = func(context.Context, *daemon.Config, string, runtimepath.Inputs) error { calls.Add(1); return nil }
	path := filepath.Join(prepared.root, ".weft", "daemon.lock")
	parent, cancel := context.WithCancel(t.Context())
	ctx := &schedulerAcquisitionContext{Context: parent, path: path, reached: make(chan struct{})}
	done := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		done <- runPreparedScheduler(schedulerCommand(ctx), daemon.DefaultConfig(), root, prepared)
	}()
	defer func() {
		cancel()
		_ = gate.Close()
		<-exited
	}()
	select {
	case <-ctx.reached:
	case err := <-done:
		t.Fatalf("scheduler exited before acquisition barrier: %v", err)
	}
	file, err := openSchedulerLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	err = trySchedulerFileLock(file)
	_ = file.Close()
	if !errors.Is(err, errSchedulerLockBusy) {
		t.Fatalf("scheduler did not hold first lifetime lock at acquisition barrier: %v", err)
	}
	if err = os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	_ = gate.Close()
	if err = <-done; err == nil || !strings.Contains(err.Error(), "replaced") {
		t.Fatalf("substituted held inode admitted: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("inode mismatch reached scheduling")
	}
}

func TestSchedulerStart_LockPrecedesScheduling(t *testing.T) {
	isolateScheduler(t)
	root := schedulerTestRoot(t)
	t.Setenv("WEFT_DB", filepath.Join(root, "z-store.db"))
	prepared, err := prepareSchedulerRuntime(root, captureFixtureInputs().Inputs)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(prepared.root, ".weft", "daemon.lock")
	gate, err := openSchedulerLockFile(path + ".guard")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Close() }()
	if err = trySchedulerFileLock(gate); err != nil {
		t.Fatal(err)
	}
	file, err := openSchedulerLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err = trySchedulerFileLock(file); err != nil {
		t.Fatal(err)
	}
	// Simulate a holder paused between native acquisition and its metadata write.
	old := DaemonRunner
	defer func() { DaemonRunner = old }()
	var calls atomic.Int32
	DaemonRunner = func(context.Context, *daemon.Config, string, runtimepath.Inputs) error { calls.Add(1); return nil }
	done := make(chan error, 1)
	go func() {
		done <- runPreparedScheduler(schedulerCommand(t.Context()), daemon.DefaultConfig(), root, prepared)
	}()
	select {
	case err := <-done:
		t.Fatalf("contender bypassed publication gate: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err = os.Stat(filepath.Join(prepared.root, ".weft", "daemon.pid")); !os.IsNotExist(err) {
		t.Fatal("PID published before admission")
	}
	data, err := json.Marshal(schedulerHolderInfo{PID: os.Getpid(), PIDFile: filepath.Join(prepared.root, ".weft", "daemon.pid")})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.WriteAt(data, 0); err != nil {
		t.Fatal(err)
	}
	if err = unlockSchedulerFile(gate); err != nil {
		t.Fatal(err)
	}
	var held *SchedulerAlreadyRunningError
	if err = <-done; !errors.As(err, &held) {
		t.Fatalf("missing typed holder after metadata publication: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatal("contender scheduled before admission")
	}
}

func TestSchedulerRuntime_PreparedSelectionReused(t *testing.T) {
	isolateScheduler(t)
	root := schedulerTestRoot(t)
	t.Setenv("WEFT_DB", filepath.Join(root, ".weft", "sdlc.db"))
	discover := daemonSchedulerDiscoverEnabled
	defer func() { daemonSchedulerDiscoverEnabled = discover }()
	var selections atomic.Int32
	daemonSchedulerDiscoverEnabled = func(root string, cfg *config.Config, strict ...bool) ([]plugin.DiscoveredPlugin, error) {
		selections.Add(1)
		return discover(root, cfg, strict...)
	}
	old := DaemonRunner
	defer func() { DaemonRunner = old }()
	DaemonRunner = func(ctx context.Context, cfg *daemon.Config, root string, inputs runtimepath.Inputs) error {
		prepared, ok := ctx.Value(preparedSchedulerKey{}).(*preparedSchedulerRuntime)
		if !ok || prepared.manager == nil || prepared.router == nil {
			t.Error("runner did not receive prepared manager/router")
		}
		return defaultDaemonRunner(ctx, cfg, root, inputs)
	}
	cfg := daemon.DefaultConfig()
	// A declared broken profile refuses after consuming preparation; an empty
	// declaration list now still exposes the built-in catalogue.
	cfg.Executors = []daemon.ExecutorDefinition{{Name: "fixture", Adapter: "missing-adapter"}}
	err := runSchedulerMode(schedulerCommand(t.Context()), cfg, root, captureFixtureInputs().Inputs)
	var unavailable interface{ ReasonCode() string }
	if !errors.As(err, &unavailable) || unavailable.ReasonCode() != "STAGE_ENGINE_UNAVAILABLE" {
		t.Fatalf("runtime composition: %v", err)
	}
	if selections.Load() != 1 {
		t.Fatalf("runtime independently selected/loaded again: %d discoveries", selections.Load())
	}
	if err = defaultDaemonRunner(t.Context(), cfg, root, captureFixtureInputs().Inputs); err == nil || !strings.Contains(err.Error(), "preparation") {
		t.Fatalf("unprepared runtime silently reloaded: %v", err)
	}
}

func TestSchedulerStart_NonlocalRootFallback(t *testing.T) {
	root := schedulerTestRoot(t)
	// Exercise the same admission path with a provider selection that declares
	// no local store. Cross-root remote exclusion is the provider's responsibility.
	prepared := newPreparedSchedulerRuntime(captureFixtureInputs().Inputs)
	prepared.manager, prepared.root, prepared.owner = plugin.NewPluginManager(), root, "remote"
	held, err := acquireSchedulerLock(t.Context(), filepath.Join(root, ".weft", "daemon.lock"), filepath.Join(root, ".weft", "daemon.pid"))
	if err != nil {
		t.Fatal(err)
	}
	defer held.close()
	old := DaemonRunner
	defer func() { DaemonRunner = old }()
	DaemonRunner = func(context.Context, *daemon.Config, string, runtimepath.Inputs) error {
		t.Fatal("nonlocal root contention admitted")
		return nil
	}
	err = runPreparedScheduler(schedulerCommand(t.Context()), daemon.DefaultConfig(), root, prepared)
	var busy *SchedulerAlreadyRunningError
	if !errors.As(err, &busy) || busy.LockPath != held.path {
		t.Fatalf("nonlocal root fallback: %v", err)
	}
}

func TestRunPreparedSchedulerRefusesUncapturedInputs(t *testing.T) {
	root := schedulerTestRoot(t)
	prepared := &preparedSchedulerRuntime{manager: plugin.NewPluginManager(), root: root}
	old := DaemonRunner
	t.Cleanup(func() { DaemonRunner = old })
	DaemonRunner = func(context.Context, *daemon.Config, string, runtimepath.Inputs) error {
		t.Fatal("uncaptured runtime reached daemon runner")
		return nil
	}
	err := runPreparedScheduler(schedulerCommand(t.Context()), daemon.DefaultConfig(), root, prepared)
	if !errors.Is(err, errSchedulerRuntimeInputsUncaptured) || err.Error() != "scheduler runtime inputs were not captured" {
		t.Fatalf("uncaptured runtime refusal: %v", err)
	}
	for _, name := range []string{"daemon.lock", "daemon.pid"} {
		if _, err := os.Stat(filepath.Join(root, ".weft", name)); !os.IsNotExist(err) {
			t.Fatalf("uncaptured runtime touched %s: %v", name, err)
		}
	}
}
