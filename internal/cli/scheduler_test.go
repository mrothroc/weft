package cli

// scheduler_test.go covers the top-level `weft scheduler` cluster that replaced
// the retired daemon scheduler mode:
//   - scheduler start orchestration (generate-config / dry-run / config validate
//     / hand-off to runSchedulerMode) — tested on fresh command instances to
//     avoid the rootCmd PersistentPreRunE app boot;
//   - scheduler status rendering from the PID file;
//   - capability gating on daemon:scheduler-frontier — tested through the REAL
//     rootCmd + applyClusterCapabilityGates so Hidden + the guard error are both
//     exercised (the local backend advertises the capability; a synthesized
//     cloud backend does not).
//
// Run: go test ./internal/cli/ -run 'Scheduler|ClusterGate|DaemonClusterCap' -count=1

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/daemon"
)

// newTestSchedulerStartCmd builds a fresh `scheduler start` command wired to the
// real runSchedulerStart, avoiding mutation of the package-global command.
func newTestSchedulerStartCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "start",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(c *cobra.Command, a []string) error {
			defer bindFixtureProject()()
			return runSchedulerStart(c, a, captureFixtureInputs().Inputs)
		},
	}
	cmd.Flags().String("config", "", "path to daemon config file")
	cmd.Flags().Bool("dry-run", false, "validate config and print summary without starting")
	cmd.Flags().Bool("generate-config", false, "write default config file and exit")
	cmd.Flags().Bool("silent", true, "suppress log output") // silent in tests
	return cmd
}

// newTestSchedulerStatusCmd builds a fresh `scheduler status` command wired to
// the real runSchedulerStatus.
func newTestSchedulerStatusCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:           "status",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE:          runSchedulerStatus,
	}
	cmd.Flags().Bool("json", false, "output status as JSON")
	return cmd
}

func chdirTemp(t *testing.T) string {
	t.Helper()
	tmpDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(tmpDir, ".weft"), 0o755); err != nil {
		t.Fatalf("creating .weft dir: %v", err)
	}
	origDir, _ := os.Getwd()
	if err := os.Chdir(tmpDir); err != nil {
		t.Fatalf("chdir: %v", err)
	}
	t.Cleanup(func() { _ = os.Chdir(origDir) })
	return tmpDir
}

// --- scheduler start orchestration ------------------------------------------

func TestSchedulerStart_GenerateConfig(t *testing.T) {
	tmpDir := chdirTemp(t)

	cmd := newTestSchedulerStartCmd()
	cmd.SetArgs([]string{"--generate-config"})
	cmd.SetContext(context.Background())
	if err := cmd.Execute(); err != nil {
		t.Fatalf("generate-config failed: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(tmpDir, ".weft", "daemon.yaml"))
	if err != nil {
		t.Fatalf("reading generated config: %v", err)
	}
	if !strings.Contains(string(data), "max_concurrent") {
		t.Errorf("generated config missing max_concurrent")
	}
}

func TestSchedulerStart_DryRun(t *testing.T) {
	tmpDir := chdirTemp(t)

	var out bytes.Buffer
	cmd := newTestSchedulerStartCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--dry-run"})
	cmd.SetContext(context.Background())
	if err := cmd.Execute(); err != nil {
		t.Fatalf("dry-run failed: %v", err)
	}

	// dry-run writes NO PID file and does not start the scheduler.
	if _, err := os.Stat(filepath.Join(tmpDir, ".weft", "daemon.pid")); err == nil {
		t.Errorf("PID file should not exist after dry-run")
	}
}

func TestSchedulerStart_InvalidConfig(t *testing.T) {
	tmpDir := chdirTemp(t)

	cfg := "max_concurrent: 0\nexecutors:\n  - name: test\n    adapter: claude\n    max_concurrent: 1\n"
	if err := os.WriteFile(filepath.Join(tmpDir, ".weft", "daemon.yaml"), []byte(cfg), 0o644); err != nil {
		t.Fatalf("writing invalid config: %v", err)
	}

	cmd := newTestSchedulerStartCmd()
	cmd.SetArgs([]string{"--dry-run"})
	cmd.SetContext(context.Background())
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error for invalid config")
	}
	if !strings.Contains(err.Error(), "max_concurrent") {
		t.Errorf("error = %q, want it to mention max_concurrent", err.Error())
	}
}

// TestSchedulerStart_ReachesSchedulerLoop proves scheduler start hands off to the
// UNCHANGED runSchedulerMode (the dependency-frontier automation) rather than a
// reimplemented loop: with DaemonRunner nil, runSchedulerMode surfaces its
// "daemon runner not initialized" error.
func TestSchedulerStart_ReachesSchedulerLoop(t *testing.T) {
	tmpDir := chdirTemp(t)

	saved := DaemonRunner
	DaemonRunner = nil
	t.Cleanup(func() { DaemonRunner = saved })

	cmd := newTestSchedulerStartCmd()
	cmd.SetArgs(nil)
	cmd.SetContext(context.Background())
	err := cmd.Execute()
	if err == nil {
		t.Fatal("expected error when DaemonRunner is nil")
	}
	if !strings.Contains(err.Error(), "daemon runner not initialized") {
		t.Errorf("error = %q, want 'daemon runner not initialized' (runSchedulerMode must be reached)", err.Error())
	}

	// runSchedulerMode writes then removes the PID file; it must be cleaned up
	// after the error return (defer os.Remove in runSchedulerMode).
	if _, err := os.Stat(filepath.Join(tmpDir, ".weft", "daemon.pid")); err == nil {
		t.Errorf("PID file should be cleaned up after scheduler start error")
	}
}

// --- scheduler status --------------------------------------------------------

func TestSchedulerStatus_Running(t *testing.T) {
	tmpDir := chdirTemp(t)
	if err := os.WriteFile(filepath.Join(tmpDir, ".weft", "daemon.pid"), []byte("4242"), 0o644); err != nil {
		t.Fatalf("writing pid file: %v", err)
	}

	savedAlive := isProcessAliveFn
	isProcessAliveFn = func(pid int) bool { return pid == 4242 }
	t.Cleanup(func() { isProcessAliveFn = savedAlive })

	var out bytes.Buffer
	cmd := newTestSchedulerStatusCmd()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--json"})
	cmd.SetContext(context.Background())
	if err := cmd.Execute(); err != nil {
		t.Fatalf("status failed: %v", err)
	}

	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("status --json not valid JSON: %v (%q)", err, out.String())
	}
	if got["state"] != "running" {
		t.Errorf("state = %v, want running", got["state"])
	}
	if got["pid"] != float64(4242) {
		t.Errorf("pid = %v, want 4242", got["pid"])
	}
}

func TestSchedulerStatus_StaleStopped(t *testing.T) {
	tmpDir := chdirTemp(t)
	pidPath := filepath.Join(tmpDir, ".weft", "daemon.pid")
	if err := os.WriteFile(pidPath, []byte("4242"), 0o644); err != nil {
		t.Fatalf("writing pid file: %v", err)
	}

	savedAlive := isProcessAliveFn
	isProcessAliveFn = func(int) bool { return false } // stale
	t.Cleanup(func() { isProcessAliveFn = savedAlive })

	var out bytes.Buffer
	cmd := newTestSchedulerStatusCmd()
	cmd.SetOut(&out)
	cmd.SetArgs(nil)
	cmd.SetContext(context.Background())
	if err := cmd.Execute(); err != nil {
		t.Fatalf("status failed: %v", err)
	}
	if !strings.Contains(out.String(), "not running") {
		t.Errorf("status output = %q, want 'not running'", out.String())
	}
	// Status is read-only: only an admitted startup replaces this artifact.
	if got, err := os.ReadFile(pidPath); err != nil || string(got) != "4242" {
		t.Errorf("status changed stale PID file: %q, %v", got, err)
	}
	for _, want := range []string{"stale pid file at " + pidFilePath(), "pid 4242 not alive"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("status output %q missing %q", out.String(), want)
		}
	}
}

// TestSchedulerStatus_StaleReadPreservesSuccessorPID pauses status after its
// stale read. A real admitted startup publishes while the liveness probe waits.
func TestSchedulerStatus_StaleReadPreservesSuccessorPID(t *testing.T) {
	for _, jsonOutput := range []bool{false, true} {
		t.Run(fmt.Sprintf("json=%t", jsonOutput), func(t *testing.T) {
			root := schedulerStatusStartRoot(t)
			pidPath := filepath.Join(root, ".weft", "daemon.pid")
			if err := os.WriteFile(pidPath, []byte("4242"), 0600); err != nil {
				t.Fatal(err)
			}
			saved := isProcessAliveFn
			defer func() { isProcessAliveFn = saved }()
			var stop func()
			isProcessAliveFn = func(pid int) bool {
				if pid == 4242 {
					stop = startStatusSuccessor(t, root)
					return false
				}
				return pid == os.Getpid()
			}
			defer func() {
				if stop != nil {
					stop()
				}
			}()
			var out bytes.Buffer
			cmd := newTestSchedulerStatusCmd()
			cmd.SetOut(&out)
			if jsonOutput {
				cmd.SetArgs([]string{"--json"})
			}
			if err := cmd.Execute(); err != nil {
				t.Fatal(err)
			}
			if stop == nil {
				t.Fatal("status did not reach stale-read barrier")
			}
			if jsonOutput {
				var snapshot map[string]any
				if err := json.Unmarshal(out.Bytes(), &snapshot); err != nil {
					t.Fatal(err)
				}
				if snapshot["state"] != "stopped" || snapshot["pid"] != nil {
					t.Fatalf("stale snapshot: %s", out.String())
				}
			} else if !strings.Contains(out.String(), "pid 4242 not alive") {
				t.Fatalf("stale snapshot: %s", out.String())
			}
			got, err := readPIDFile(pidPath)
			if err != nil || got != os.Getpid() {
				t.Fatalf("status removed successor PID: got %d, err %v", got, err)
			}
			next := newTestSchedulerStatusCmd()
			var current bytes.Buffer
			next.SetOut(&current)
			next.SetArgs([]string{"--json"})
			if err := next.Execute(); err != nil {
				t.Fatal(err)
			}
			var status struct {
				State string
				PID   int
			}
			if err := json.Unmarshal(current.Bytes(), &status); err != nil {
				t.Fatal(err)
			}
			if status.State != "running" || status.PID != os.Getpid() {
				t.Fatalf("successor status: %s", current.String())
			}
		})
	}
}

func TestSchedulerStart_ReplacesStalePIDUnderLock(t *testing.T) {
	root := schedulerStatusStartRoot(t)
	pidPath := filepath.Join(root, ".weft", "daemon.pid")
	if err := os.WriteFile(pidPath, []byte("4242"), 0600); err != nil {
		t.Fatal(err)
	}
	stop := startStatusSuccessor(t, root)
	stop()
	if _, err := os.Stat(pidPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("startup cleanup: %v", err)
	}
}

func schedulerStatusStartRoot(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("native scheduler locks unsupported")
	}
	root := chdirTemp(t)
	var err error
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("WEFT_HOME", t.TempDir())
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	t.Setenv("WEFT_DB", filepath.Join(root, ".weft", "sdlc.db"))
	markProjectFixture(t, root)
	if err := os.WriteFile(filepath.Join(root, ".weft", "config.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	return root
}

func startStatusSuccessor(t *testing.T, root string) func() {
	t.Helper()
	saved := DaemonRunner
	ready := make(chan error, 1)
	ctx, cancel := context.WithCancel(t.Context())
	DaemonRunner = func(ctx context.Context, _ *daemon.Config, _ string, inputs runtimepath.Inputs) error {
		pidPath := filepath.Join(root, ".weft", "daemon.pid")
		pid, err := readPIDFile(pidPath)
		if err == nil && pid != os.Getpid() {
			err = fmt.Errorf("startup retained stale pid %d, want %s", pid, strconv.Itoa(os.Getpid()))
		}
		held, lockErr := acquireSchedulerLock(ctx, filepath.Join(root, ".weft", "daemon.lock"), pidPath)
		if held != nil {
			held.close()
		}
		var busy *SchedulerAlreadyRunningError
		if err == nil && !errors.As(lockErr, &busy) {
			err = fmt.Errorf("PID published without root lock: %v", lockErr)
		}
		ready <- err
		<-ctx.Done()
		return nil
	}
	done := make(chan error, 1)
	cmd := newTestSchedulerStartCmd()
	cmd.SetContext(ctx)
	go func() { done <- cmd.Execute() }()
	stop := func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		DaemonRunner = saved
	}
	select {
	case err := <-ready:
		if err != nil {
			stop()
			t.Fatal(err)
		}
	case err := <-done:
		cancel()
		DaemonRunner = saved
		t.Fatalf("successor startup failed: %v", err)
	case <-time.After(5 * time.Second):
		stop()
		t.Fatal("successor did not publish PID")
	}
	return stop
}

// --- capability gating (KEY AC) ---------------------------------------------

// TestSchedulerCluster_GatedByFrontierCapability is the AC gating check applied
// to the real rootCmd. With a cloud advertised set (no scheduler-frontier) the
// scheduler subcommands are hidden and rejected on direct invocation; with a
// local set (scheduler-frontier advertised) they are visible and dispatchable.
// It mutates package-global commands, so it restores them via a final
// scheduler-frontier pass + t.Cleanup, mirroring TestClusterGate_WorkerRegister-
// AbsentInOSS.
func TestSchedulerCluster_GatedByFrontierCapability(t *testing.T) {
	execScheduler := func(args ...string) error {
		rootCmd.SetArgs(args)
		return executeFixtureRoot(t)
	}
	origDiscover := clusterGateDiscoverManifests
	origStartHidden := schedulerStartCmd.Hidden
	origStatusHidden := schedulerStatusCmd.Hidden
	origParentHidden := schedulerCmd.Hidden
	t.Cleanup(func() {
		clusterGateDiscoverManifests = origDiscover
		// Restore EVERY gated command (worker + scheduler) to pass-through by
		// advertising the full capability superset. Applying a narrower set would
		// leave sibling worker-operator commands gated and break the worker
		// functional tests that invoke them directly afterwards (the gate mutates
		// package-global commands). Mirrors the worker gating test's un-gate.
		applyClusterCapabilityGates(rootCmd, map[string]bool{
			"daemon:worker-lifecycle":   true,
			"daemon:worker-fleet":       true,
			"daemon:worker-operator":    true,
			"daemon:scheduler-frontier": true,
		})
		schedulerStartCmd.Hidden = origStartHidden
		schedulerStatusCmd.Hidden = origStatusHidden
		schedulerCmd.Hidden = origParentHidden
	})

	// Cloud backend: advertises worker caps but NOT scheduler-frontier.
	cloud := map[string]bool{
		"daemon:worker-lifecycle": true,
		"daemon:worker-fleet":     true,
		"daemon:worker-operator":  true,
	}
	applyClusterCapabilityGates(rootCmd, cloud)

	if !schedulerStartCmd.Hidden {
		t.Fatalf("cloud: `weft scheduler start` must be hidden from --help")
	}
	if !schedulerStatusCmd.Hidden {
		t.Fatalf("cloud: `weft scheduler status` must be hidden from --help")
	}
	// Direct invocation of the gated leaf must error naming the missing capability.
	if err := execScheduler("scheduler", "start"); err == nil {
		t.Fatalf("cloud: `weft scheduler start` must error on direct invocation")
	} else if !strings.Contains(err.Error(), "unavailable") ||
		!strings.Contains(err.Error(), "does not advertise daemon:scheduler-frontier") {
		t.Fatalf("cloud: rejection must name the missing capability, got: %v", err)
	}
	// Every scheduler subcommand is gated on the same capability, so the parent
	// is pruned: bare `weft scheduler` reports the cluster unavailable.
	if !schedulerCmd.Hidden {
		t.Fatalf("cloud: `weft scheduler` parent must be hidden when all subcommands are gated")
	}
	if err := execScheduler("scheduler"); err == nil {
		t.Fatalf("cloud: bare `weft scheduler` must error when no subcommands are available")
	} else if !strings.Contains(err.Error(), "scheduler unavailable") {
		t.Fatalf("cloud: bare `weft scheduler` rejection should say 'scheduler unavailable', got: %v", err)
	}
	// --help on the gated leaf must not leak usage.
	var helpBuf bytes.Buffer
	schedulerStartCmd.SetErr(&helpBuf)
	schedulerStartCmd.SetOut(&helpBuf)
	if err := execScheduler("scheduler", "start", "--help"); err != nil {
		t.Fatalf("cloud: `weft scheduler start --help` should not error, got: %v", err)
	}
	if strings.Contains(helpBuf.String(), "Usage:") {
		t.Fatalf("cloud: gated `--help` leaked usage:\n%s", helpBuf.String())
	}
	if !strings.Contains(helpBuf.String(), "does not advertise daemon:scheduler-frontier") {
		t.Fatalf("cloud: gated `--help` must state unavailability, got:\n%s", helpBuf.String())
	}
	schedulerStartCmd.SetErr(nil)
	schedulerStartCmd.SetOut(nil)

	// Local backend: scheduler-frontier advertised -> visible + dispatchable.
	local := map[string]bool{
		"daemon:worker-lifecycle":   true,
		"daemon:scheduler-frontier": true,
	}
	applyClusterCapabilityGates(rootCmd, local)
	if schedulerStartCmd.Hidden {
		t.Fatalf("local: `weft scheduler start` must be visible when scheduler-frontier is advertised")
	}
	if schedulerStatusCmd.Hidden {
		t.Fatalf("local: `weft scheduler status` must be visible when scheduler-frontier is advertised")
	}
	if schedulerCmd.Hidden {
		t.Fatalf("local: `weft scheduler` parent must be visible when it has a visible subcommand")
	}
	// The un-gated leaf must no longer carry the erroring guard: `scheduler
	// status` with no live scheduler reports "not running" (its real RunE runs),
	// proving the gate was lifted rather than merely un-hidden.
	chdirTemp(t)
	var out bytes.Buffer
	schedulerStatusCmd.SetOut(&out)
	t.Cleanup(func() { schedulerStatusCmd.SetOut(nil) })
	if err := execScheduler("scheduler", "status"); err != nil {
		t.Fatalf("local: `weft scheduler status` must run its real handler, got: %v", err)
	}
	if !strings.Contains(out.String(), "not running") {
		t.Fatalf("local: `weft scheduler status` real handler expected 'not running', got: %q", out.String())
	}
}
