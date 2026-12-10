package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	coreproto "wefthq.dev/weft/core/plugin/daemonproto"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/daemon/daemonproto"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/storepaths"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

// SchedulerAlreadyRunningError identifies native singleton contention. PIDFile
// belongs to the actual holder, which may have started from a different root.
type SchedulerAlreadyRunningError struct {
	PIDFile, LockPath string
	HolderPID         int
}

func (e *SchedulerAlreadyRunningError) Error() string {
	return fmt.Sprintf("scheduler already running: holder pid file %s, lock %s", e.PIDFile, e.LockPath)
}
func (e *SchedulerAlreadyRunningError) SchedulerHolder() (string, string) {
	return e.PIDFile, e.LockPath
}

type schedulerHolderInfo struct {
	PID     int    `json:"pid"`
	PIDFile string `json:"pid_file"`
}
type schedulerHeldLock struct {
	file, gate *os.File
	path       string
}

var errSchedulerLockBusy = errors.New("scheduler lock busy")
var errSchedulerRuntimeInputsUncaptured = errors.New("scheduler runtime inputs were not captured")

func (l *schedulerHeldLock) close() { _ = l.file.Close(); _ = l.gate.Close() }
func (l *schedulerHeldLock) validate() error {
	if err := validateSchedulerLockFile(l.file, l.path); err != nil {
		return err
	}
	return validateSchedulerLockFile(l.gate, l.path+".guard")
}

func acquireSchedulerLock(ctx context.Context, path, pidPath string) (*schedulerHeldLock, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	gate, err := openSchedulerLockFile(path + ".guard")
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			_ = gate.Close()
		}
	}()
	for {
		if err = validateSchedulerLockFile(gate, path+".guard"); err != nil {
			return nil, err
		}
		err = trySchedulerFileLock(gate)
		if !errors.Is(err, errSchedulerLockBusy) {
			break
		}
		timer := time.NewTimer(10 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = unlockSchedulerFile(gate) }()
	file, err := openSchedulerLockFile(path)
	if err != nil {
		return nil, err
	}
	defer func() {
		if !success {
			_ = file.Close()
		}
	}()
	held := &schedulerHeldLock{file: file, gate: gate, path: path}
	if err = held.validate(); err != nil {
		return nil, err
	}
	err = trySchedulerFileLock(file)
	if errors.Is(err, errSchedulerLockBusy) {
		if err = held.validate(); err != nil {
			return nil, err
		}
		var holder schedulerHolderInfo
		if err = json.NewDecoder(io.LimitReader(file, 4096)).Decode(&holder); err != nil {
			return nil, fmt.Errorf("reading scheduler holder at %s: %w", path, err)
		}
		if holder.PID <= 0 || !filepath.IsAbs(holder.PIDFile) {
			return nil, fmt.Errorf("invalid scheduler holder metadata at %s", path)
		}
		return nil, &SchedulerAlreadyRunningError{PIDFile: holder.PIDFile, LockPath: path, HolderPID: holder.PID}
	}
	if err != nil {
		return nil, err
	}
	if err = held.validate(); err != nil {
		return nil, err
	}
	data, err := json.Marshal(schedulerHolderInfo{PID: os.Getpid(), PIDFile: pidPath})
	if err != nil {
		return nil, err
	}
	if err = file.Truncate(0); err != nil {
		return nil, err
	}
	if _, err = file.WriteAt(data, 0); err != nil {
		return nil, err
	}
	success = true
	return held, nil
}

func runSchedulerMode(cmd *cobra.Command, cfg *daemon.Config, root string, inputs runtimepath.Inputs) error {
	closeScope, scopeErr := maintenanceCommandScope(cmd, root, "scheduler", inputs)
	if scopeErr != nil {
		return scopeErr
	}
	defer closeScope()
	if DaemonRunner == nil {
		return fmt.Errorf("daemon runner not initialized; ensure daemon subsystems are wired")
	}
	prepared, err := prepareSchedulerRuntime(root, inputs)
	if err != nil {
		return err
	}
	return runPreparedScheduler(cmd, cfg, root, prepared)
}

func runPreparedScheduler(cmd *cobra.Command, cfg *daemon.Config, root string, prepared *preparedSchedulerRuntime) error {
	if prepared == nil || prepared.inputs == nil {
		if prepared != nil && prepared.manager != nil {
			_ = prepared.manager.Close()
		}
		return errSchedulerRuntimeInputsUncaptured
	}
	closeScope, scopeErr := maintenanceCommandScope(cmd, root, "scheduler", prepared.inputs.paths)
	if scopeErr != nil {
		_ = prepared.manager.Close()
		return scopeErr
	}
	defer closeScope()
	pidPath := filepath.Join(prepared.root, ".weft", "daemon.pid")
	var locks []*schedulerHeldLock
	published := false
	defer func() {
		_ = prepared.manager.Close()
		if published {
			_ = os.Remove(pidPath)
		}
		for i := len(locks) - 1; i >= 0; i-- {
			locks[i].close()
		}
	}()
	paths := []string{filepath.Join(prepared.root, ".weft", "daemon.lock")}
	if prepared.local {
		paths = append(paths, prepared.storePath+".scheduler.lock")
	}
	sort.Strings(paths)
	for i, path := range paths {
		if i > 0 && path == paths[i-1] {
			continue
		}
		held, err := acquireSchedulerLock(cmd.Context(), path, pidPath)
		if err != nil {
			return err
		}
		locks = append(locks, held)
	}
	for _, held := range locks {
		if err := held.validate(); err != nil {
			return err
		}
	}
	if prepared.local {
		current, err := storepaths.NormalizeStorePath(prepared.storePath)
		if err != nil {
			return err
		}
		if current != prepared.storePath {
			return fmt.Errorf("scheduler store resolution changed: %s now resolves to %s", prepared.storePath, current)
		}
	}
	if err := writePIDFile(pidPath); err != nil {
		return fmt.Errorf("writing PID file: %w", err)
	}
	published = true
	ctx, cancel := context.WithCancel(context.WithValue(cmd.Context(), preparedSchedulerKey{}, prepared))
	defer cancel()
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)
	go func() {
		select {
		case <-sigCh:
			cancel()
		case <-ctx.Done():
		}
	}()
	fmt.Printf("Starting daemon (pid %d, %d executors, max_concurrent=%d)\n", os.Getpid(), len(cfg.Executors), cfg.MaxConcurrent)
	return DaemonRunner(ctx, cfg, root, prepared.inputs.paths)
}

// loadDaemonConfig loads daemon configuration from the given path or the default
// location at <projectRoot>/.weft/daemon.yaml.
func loadDaemonConfig(projectRoot, configPath string) (*daemon.Config, error) {
	if configPath != "" {
		return loadConfigFromFile(configPath)
	}
	return daemon.LoadConfig(projectRoot)
}

// loadConfigFromFile reads and parses a daemon config from an explicit file path.
func loadConfigFromFile(path string) (*daemon.Config, error) {
	return daemon.LoadConfigFile(path, nil)
}

// writePIDFile writes the current process ID to the given path.
func writePIDFile(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(strconv.Itoa(os.Getpid())), 0o644)
}

// storeTaskLocker implements worker.TaskLocker by routing the completion lock
// over the daemon plugin protocol (daemon_lock / daemon_unlock). It sets/clears
// the task's LockedBy field to prevent executors from bypassing gate evaluation
// by calling `weft tasks complete` directly.
//
// The lock ceremony (claim-for-locker + RepairZombie + LockedBy set) lives in
// the active plugin's daemon_lock handler (plugins/weft-local/pluginserver/
// bridge_daemon_lock.go), so the host stays domain-neutral: it owns no SQLite
// store and no TaskService, only the protocol round-trip. This is the worker
// half of the no-privileged-plugin host boundary.
type storeTaskLocker struct {
	router *plugin.ComponentRouter
}

// The lock wire contract (daemon_lock / daemon_unlock + LockParams) is the
// shared declaration in internal/daemon/daemonproto — imported by this locker
// AND the plugin handlers (plugins/weft-local/pluginserver
// bridge_daemon_lock.go) so the two sides cannot drift.

func (l *storeTaskLocker) LockTask(ctx context.Context, taskID, lockerID string) error {
	return l.route(ctx, daemonproto.MethodDaemonLock, daemonproto.LockParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), TaskID: taskID, LockerID: lockerID})
}

func (l *storeTaskLocker) UnlockTask(ctx context.Context, taskID, lockerID string) error {
	return l.route(ctx, daemonproto.MethodDaemonUnlock, daemonproto.LockParams{WorkerExecutionBinding: coreproto.BindingFromContext(ctx), TaskID: taskID, LockerID: lockerID})
}

// route marshals the params and dispatches the method over the daemon
// component, reusing the shared param-encode + protocol-error mapping helpers
// (daemon_worker_plugin_backend.go) so the locker behaves identically to the
// other protocol-backed worker calls.
func (l *storeTaskLocker) route(ctx context.Context, method string, params daemonproto.LockParams) error {
	if l.router == nil {
		return fmt.Errorf("daemon task locker requires an active daemon plugin provider")
	}
	rawParams, err := marshalPluginWorkerParams(params)
	if err != nil {
		return err
	}
	resp, err := l.router.RouteDaemon(ctx, &plugin.Request{
		Type:      plugin.TypeRequest,
		Method:    method,
		Params:    rawParams,
		RequestID: uuid.NewString(),
	})
	if err != nil {
		return MapPluginWorkerError(ctx, err)
	}
	if resp == nil {
		return fmt.Errorf("daemon plugin %s returned nil response", method)
	}
	if resp.Error != nil {
		return MapPluginWorkerError(ctx, resp.Error)
	}
	return nil
}

// printConfigSummary prints a human-readable summary of the daemon config.
func printConfigSummary(cfg *daemon.Config) {
	fmt.Printf("Daemon Configuration Summary:\n")
	fmt.Printf("  max_concurrent:    %d\n", cfg.MaxConcurrent)
	fmt.Printf("  dispatch_interval: %s\n", cfg.DispatchInterval)
	fmt.Printf("  session_timeout:   %s\n", cfg.SessionTimeout)
	fmt.Printf("  execution_timeout: %s\n", cfg.ExecutionTimeout)
	fmt.Printf("  drain_timeout:     %s\n", cfg.DrainTimeout)
	fmt.Printf("  executors:         %d\n", len(cfg.Executors))
	for i, ex := range cfg.Executors {
		fmt.Printf("    [%d] %s (adapter=%s, max_concurrent=%d)\n",
			i, ex.Name, ex.Adapter, ex.MaxConcurrent)
	}
}
