package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"
	"wefthq.dev/weft/internal/config"
	"wefthq.dev/weft/internal/daemon/maintenance"
	"wefthq.dev/weft/internal/daemon/maintenance/maintenancetest"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
	"wefthq.dev/weft/internal/worker/runtimepath"
)

func maintenanceCLIIntent(t *testing.T) string {
	t.Helper()
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	t.Chdir(root)
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	maintenancetest.PublishIntent(t, root)
	return root
}
func requireMaintenanceCLIRefusal(t *testing.T, err error) {
	t.Helper()
	var refusal *maintenance.Refusal
	if !errors.As(err, &refusal) || refusal.Session != "plan" {
		t.Fatalf("startup bypassed maintenance: %v", err)
	}
}
func TestM0SchedulerStartupRefusesBeforePreparation(t *testing.T) {
	root := maintenanceCLIIntent(t)
	requireMaintenanceCLIRefusal(t, defaultDaemonRunner(t.Context(), nil, root, captureFixtureInputs().Inputs))
}
func TestM0WorkerStartupRefusesBeforeEffects(t *testing.T) {
	maintenanceCLIIntent(t)
	command := &cobra.Command{}
	command.SetContext(context.Background())
	requireMaintenanceCLIRefusal(t, runWorkerStartForeground(command, captureFixtureInputs().Inputs))
	requireMaintenanceCLIRefusal(t, runWorkerStartDetached(command, runtimepath.CaptureProcess()))
	requireMaintenanceCLIRefusal(t, runHeadlessWorkerChild(command, "child", "unused", captureFixtureInputs().Inputs))
}
func TestM0PluginStartupRefusesBeforeActivation(t *testing.T) {
	root := maintenanceCLIIntent(t)
	_, err := prepareSchedulerRuntime(root, captureFixtureInputs().Inputs)
	requireMaintenanceCLIRefusal(t, err)
	_, _, _, err = loadWorkerPlugins(t.Context(), root, "")
	requireMaintenanceCLIRefusal(t, err)
}
func TestM0ExplicitEnrollmentRefusesBeforeEffects(t *testing.T) {
	root := maintenanceCLIIntent(t)
	command := &cobra.Command{}
	command.SetContext(t.Context())
	command.Flags().String("root", root, "")
	requireMaintenanceCLIRefusal(t, runAdhocEnroll(command, nil, runtimepath.CaptureProcess().Paths))
}

func TestM0CLIPreRunRefusesBeforeStartup(t *testing.T) {
	maintenanceCLIIntent(t)
	command := &cobra.Command{Use: "probe", RunE: func(*cobra.Command, []string) error { return nil }}
	command.SetContext(t.Context())
	requireMaintenanceCLIRefusal(t, initApp(command, nil, newInvocation().inputs))
}

func TestM0CLIPreRunRetainsCommandInterest(t *testing.T) {
	runtimeenv.SetRuntimeRoot(t)
	root := t.TempDir()
	t.Chdir(root)
	command := &cobra.Command{Use: "config", RunE: func(*cobra.Command, []string) error { return nil }}
	command.SetContext(t.Context())
	if err := initApp(command, nil, newInvocation().inputs); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := closeApp(command, nil); err != nil {
			t.Error(err)
		}
	}()
	lock := maintenancetest.PublishIntent(t, root)
	requireMaintenanceCLIRefusal(t, lock.CheckQuiescent(t.Context(), maintenance.Census{Complete: true}))
	if err := closeApp(command, nil); err != nil {
		t.Fatal(err)
	}
	if err := lock.CheckQuiescent(t.Context(), maintenance.Census{Complete: true}); err != nil {
		t.Fatal(err)
	}
}

// Both independent capture and explicit invocation inputs must reach the plugin
// startup barrier before discovery. This test swaps a package seam and is serial.
func TestPrepareSchedulerRuntimeForwardsInputs(t *testing.T) {
	for _, supplied := range []bool{false, true} {
		t.Run(map[bool]string{false: "capture", true: "supplied"}[supplied], func(t *testing.T) {
			runtimeenv.SetRuntimeRoot(t)
			inputs := runtimepath.CaptureProcess().Paths
			layout, err := inputs.Layout()
			if err != nil {
				t.Fatal(err)
			}
			if supplied {
				t.Setenv(runtimepath.Env, "invalid-after-capture")
			}
			reachedDiscovery := errors.New("discovery reached after captured enrollment")
			old := daemonSchedulerDiscoverEnabled
			t.Cleanup(func() { daemonSchedulerDiscoverEnabled = old })
			daemonSchedulerDiscoverEnabled = func(string, *config.Config, ...bool) ([]plugin.DiscoveredPlugin, error) {
				return nil, reachedDiscovery
			}
			if supplied {
				_, err = prepareSchedulerRuntime(t.TempDir(), inputs)
			} else {
				_, err = prepareSchedulerRuntime(t.TempDir(), captureFixtureInputs().Inputs)
			}
			if !errors.Is(err, reachedDiscovery) {
				t.Fatalf("captured inputs did not reach startup: %v", err)
			}
			if _, err := os.Stat(filepath.Join(layout.Root, "maintenance")); err != nil {
				t.Fatalf("startup did not use captured journal: %v", err)
			}
		})
	}
}
