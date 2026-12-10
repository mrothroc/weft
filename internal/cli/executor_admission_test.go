package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/worker/runtimepath"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon"
	"wefthq.dev/weft/internal/plugin"
)

const admissionUnknown = "unregistered-fixture"

func admissionProject(t *testing.T, adapter string, available bool) string {
	t.Helper()
	yaml := "max_concurrent: 2\nexecutors:\n"
	if available {
		yaml += "  - name: available-main\n    adapter: claude\n    max_concurrent: 2\n"
	}
	yaml += "  - name: custom-backend\n    adapter: " + adapter + "\n    max_concurrent: 1\n"
	root := capacityProject(t, yaml)
	t.Chdir(root)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	old := engineLookPath
	engineLookPath = nil
	t.Cleanup(func() { engineLookPath = old })
	return filepath.Join(root, ".weft", "daemon.yaml")
}

func admissionWorkerCmd(path string, detached bool) *cobra.Command {
	cmd := &cobra.Command{Use: "start", RunE: func(cmd *cobra.Command, _ []string) error { return runWorkerStart(cmd, runtimepath.CaptureProcess()) }, SilenceErrors: true, SilenceUsage: true}
	cmd.Flags().String("config", path, "")
	cmd.Flags().Bool("silent", true, "")
	cmd.Flags().Bool("detach", detached, "")
	cmd.Flags().Bool("verbose", false, "")
	cmd.Flags().Bool("quiet", false, "")
	cmd.Flags().Bool("skip-permissions", false, "")
	cmd.Flags().String(flagHeadlessWorkerID, "", "")
	cmd.Flags().String(flagHeadlessLogPath, "", "")
	return cmd
}

func admissionDiscovery(t *testing.T) (*bool, error) {
	t.Helper()
	reached := false
	stop := errors.New("admission reached plugin discovery")
	old := workerPluginDiscoverEnabled
	workerPluginDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
		reached = true
		return nil, stop
	}
	t.Cleanup(func() { workerPluginDiscoverEnabled = old })
	return &reached, stop
}

func assertAdmissionRefusal(t *testing.T, err error, message string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), "invalid daemon config") || !strings.Contains(err.Error(), admissionUnknown) || !strings.Contains(err.Error(), "custom-backend") || !strings.Contains(err.Error(), "is not registered") {
		t.Fatalf("%s: got %v", message, err)
	}
	t.Log(err)
}

func TestWorkerStartConfigRejectsUnregisteredAdapter(t *testing.T) {
	path := admissionProject(t, admissionUnknown, true)
	for _, mode := range []string{"foreground", "headless"} {
		t.Run(mode, func(t *testing.T) {
			cmd := admissionWorkerCmd(path, false)
			if mode == "headless" {
				if err := cmd.Flags().Set(flagHeadlessWorkerID, "test-child"); err != nil {
					t.Fatal(err)
				}
			}
			_, _, err := loadWorkerStartConfig(cmd, findProjectRoot(runtimepath.CaptureProcess()))
			assertAdmissionRefusal(t, err, "worker config accepted unregistered adapter")
		})
	}
}

func TestWorkerStartRejectsUnregisteredAdapter(t *testing.T) {
	path := admissionProject(t, admissionUnknown, true)
	reg := withTempRuntimeRegistry(t)
	reached, _ := admissionDiscovery(t)
	cmd := admissionWorkerCmd(path, false)
	cmd.SetArgs(nil)
	err := cmd.Execute()
	assertAdmissionRefusal(t, err, "worker start accepted unregistered adapter")
	if *reached {
		t.Fatal("worker discovery reached before config refusal")
	}
	entries, listErr := reg.List()
	if listErr != nil || len(entries) != 0 {
		t.Fatalf("refused worker published readiness: entries=%v error=%v", entries, listErr)
	}
}

func TestWorkerDetachedRejectsUnregisteredAdapter(t *testing.T) {
	path := admissionProject(t, admissionUnknown, true)
	withTempRuntimeRegistry(t)
	old := spawnHeadlessWorker
	called := false
	spawnHeadlessWorker = func(string, []string, string, time.Time, runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
		called = true
		return nil, errors.New("admission reached spawn")
	}
	t.Cleanup(func() { spawnHeadlessWorker = old })
	cmd := admissionWorkerCmd(path, true)
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs(nil)
	err := cmd.Execute()
	assertAdmissionRefusal(t, err, "detached start did not refuse the named adapter before spawn")
	if called || out.Len() != 0 {
		t.Fatalf("detached refusal spawned=%v stdout=%q", called, out.String())
	}
}

func TestWorkerModeRejectsUnregisteredAdapter(t *testing.T) {
	path := admissionProject(t, admissionUnknown, true)
	cfg, err := daemon.LoadConfigFile(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	reached, _ := admissionDiscovery(t)
	ready := false
	err = runWorkerMode(admissionWorkerCmd(path, false), cfg, findProjectRoot(runtimepath.CaptureProcess()), executor.VerbosityDefault, "test-worker", func() error { ready = true; return nil }, runtimepath.Inputs{})
	assertAdmissionRefusal(t, err, "worker mode accepted unregistered adapter")
	if ready || *reached {
		t.Fatal("worker mode progressed past refused admission")
	}
}

func TestSchedulerDryRunRejectsUnregisteredAdapter(t *testing.T) {
	path := admissionProject(t, admissionUnknown, true)
	cmd := newTestSchedulerStartCmd()
	cmd.SetArgs([]string{"--config", path, "--dry-run"})
	var err error
	out := captureStdout(t, func() { err = cmd.Execute() })
	assertAdmissionRefusal(t, err, "scheduler dry-run accepted unregistered adapter")
	assertAdmissionNoPID(t, path)
	if strings.Contains(out, "Config is valid.") || out != "" {
		t.Fatalf("refused dry-run printed success summary: %q", out)
	}
}

func TestWorkerStartRefusesDeclaredMissingBinary(t *testing.T) {
	path := admissionProject(t, "codex", true)
	withTempRuntimeRegistry(t)
	reached, _ := admissionDiscovery(t)
	cmd := admissionWorkerCmd(path, false)
	cmd.SetArgs(nil)
	err := cmd.Execute()
	var unavailable *executor.EngineUnavailableError
	if !errors.As(err, &unavailable) || unavailable.ReasonCode() != executor.StageEngineUnavailable || *reached {
		t.Fatalf("declared missing binary did not refuse before discovery: %v", err)
	}
}

func TestWorkerDetachedRefusesDeclaredMissingBinary(t *testing.T) {
	path := admissionProject(t, "codex", true)
	withTempRuntimeRegistry(t)
	old := spawnHeadlessWorker
	stop := errors.New("admission reached spawn")
	spawned := false
	spawnHeadlessWorker = func(string, []string, string, time.Time, runtimepath.ProcessInputs) (*headlessWorkerLaunch, error) {
		spawned = true
		return nil, stop
	}
	t.Cleanup(func() { spawnHeadlessWorker = old })
	cmd := admissionWorkerCmd(path, true)
	cmd.SetArgs(nil)
	err := cmd.Execute()
	var unavailable *executor.EngineUnavailableError
	if !errors.As(err, &unavailable) || unavailable.ReasonCode() != executor.StageEngineUnavailable || spawned {
		t.Fatalf("declared missing binary did not refuse before spawn: %v", err)
	}
}

func TestSchedulerDryRunAdmitsMissingBinary(t *testing.T) {
	path := admissionProject(t, "codex", true)
	cmd := newTestSchedulerStartCmd()
	cmd.SetArgs([]string{"--config", path, "--dry-run"})
	var err error
	out := captureStdout(t, func() { err = cmd.Execute() })
	if err != nil || !strings.Contains(out, "Config is valid.") {
		t.Fatalf("registered missing binary was refused by scheduler dry-run: %v stdout=%q", err, out)
	}
	assertAdmissionNoPID(t, path)
}

func TestWorkerStartMissingBinaryOnlyRefusesDeclaration(t *testing.T) {
	path := admissionProject(t, "codex", false)
	withTempRuntimeRegistry(t)
	cmd := admissionWorkerCmd(path, false)
	cmd.SetArgs(nil)
	err := cmd.Execute()
	var unavailable *executor.EngineUnavailableError
	if !errors.As(err, &unavailable) || unavailable.ReasonCode() != executor.StageEngineUnavailable {
		t.Fatalf("declared missing binary lost typed classification: %v", err)
	}
}

func assertAdmissionNoPID(t *testing.T, configPath string) {
	t.Helper()
	_, err := os.Stat(filepath.Join(filepath.Dir(configPath), "daemon.pid"))
	if !os.IsNotExist(err) {
		t.Fatalf("dry-run wrote a PID file or could not check it: %v", err)
	}
}
