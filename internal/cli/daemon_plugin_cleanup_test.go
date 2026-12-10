//go:build darwin || linux

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
)

const (
	pluginCleanupCensusDeadline = 2 * time.Second
	pluginCleanupCensusInterval = 25 * time.Millisecond
)

func TestDaemonPluginCleanupOnEnvironmentFailure(t *testing.T) {
	for _, path := range []string{"oneshot-workspace", "oneshot-getwd", "scheduler-workspace"} {
		t.Run(path, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
			t.Setenv("WEFT_RUNTIME_DIR", "")
			root := t.TempDir()
			t.Chdir(root)
			mp, leader := installDaemonCleanupFixture(t)

			bindings, err := bindingsFilePath()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(bindings), 0700); err != nil {
				t.Fatal(err)
			}
			corruptBindings := func() error {
				return os.WriteFile(bindings, []byte("corrupt"), 0600)
			}

			wantGetwdErr := os.NewSyscallError("getwd", os.ErrNotExist)
			if path == "scheduler-workspace" {
				if err := corruptBindings(); err != nil {
					t.Fatal(err)
				}
				manager, router, loadErr := loadDaemonSchedulerPlugins(root, captureFixtureInputs().Inputs)
				if manager != nil {
					t.Cleanup(func() { _ = manager.Close() })
				}
				if manager != nil || router != nil {
					t.Error("scheduler returned a manager or router on failure")
				}
				err = loadErr
			} else {
				getwd := oneShotWorkingDirectory
				t.Cleanup(func() { oneShotWorkingDirectory = getwd })
				oneShotWorkingDirectory = func() (string, error) {
					if path == "oneshot-getwd" {
						return "", wantGetwdErr
					}
					// General attachment has already resolved workspace bindings.
					if err := corruptBindings(); err != nil {
						t.Fatalf("corrupt bindings: %v", err)
					}
					return getwd()
				}
				router, cleanup, loadErr := newOneShotDaemonRouterImpl(root, "test", "test")
				if cleanup != nil {
					t.Cleanup(cleanup)
				}
				if router != nil || cleanup != nil {
					t.Error("one-shot loader returned a router or cleanup on failure")
				}
				err = loadErr
			}

			if path == "oneshot-getwd" {
				if err != wantGetwdErr {
					t.Fatalf("want direct getwd failure, got %v", err)
				}
			} else if err == nil || !strings.HasPrefix(err.Error(), "attaching workspace bindings: ") {
				t.Fatalf("want direct workspace attachment failure, got %v", err)
			}
			t.Logf("loader returned %v", err)
			if mp.State != plugin.StateInactive {
				t.Errorf("manager left fixture in state %q, want %q", mp.State, plugin.StateInactive)
			}
			assertDaemonCleanupProcessGone(t, leader)
		})
	}
}

func installDaemonCleanupFixture(t *testing.T) (*plugin.ManagedPlugin, execproc.ProcessIdentity) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "fixture.json")
	stdio := plugin.NewStdioTransport(self, "-test.run=^TestDaemonWorkspaceEnvChild$", "--", "workspace-env-child", out)
	t.Cleanup(func() { _ = stdio.Close() })
	if err := stdio.Start(); err != nil {
		t.Fatalf("start fixture: %v", err)
	}
	if _, err := plugin.Handshake(stdio, nil); err != nil {
		t.Fatalf("fixture handshake: %v", err)
	}
	stdio.StartReadLoop()
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var child struct{ PID int }
	if err := json.Unmarshal(data, &child); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), pluginCleanupCensusDeadline)
	defer cancel()
	leader, err := (procidentity.ExecutionProbe{}).Capture(ctx, child.PID)
	if err != nil {
		t.Fatalf("capture fixture process: %v", err)
	}
	if leader.Zombie || leader.ParentPID != os.Getpid() || leader.Group != child.PID {
		t.Fatalf("fixture needs a live child leading its own process group: %+v", leader)
	}

	mp := &plugin.ManagedPlugin{State: plugin.StateActive, Transport: stdio}
	original := newDaemonLoaderPluginManager
	t.Cleanup(func() { newDaemonLoaderPluginManager = original })
	newDaemonLoaderPluginManager = func() *plugin.PluginManager {
		manager := plugin.NewPluginManager()
		manager.InsertTestPlugin("workspace-fixture", mp)
		return manager
	}
	return mp, leader
}

func assertDaemonCleanupProcessGone(t *testing.T, leader execproc.ProcessIdentity) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), pluginCleanupCensusDeadline)
	defer cancel()
	ticker := time.NewTicker(pluginCleanupCensusInterval)
	defer ticker.Stop()
	probe := procidentity.ExecutionProbe{}
	// The handshaken fixture handles frames in one process and spawns no
	// descendants. Its captured leader is the complete roster to check here.
	for {
		gone, err := probe.Absent(ctx, leader)
		if gone {
			t.Log("fixture process census confirmed absence")
			return
		}
		if err != nil && !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("cannot verify fixture process cleanup: %v (remaining processes: %+v)", err, leader)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("remaining fixture processes after %v: %+v", pluginCleanupCensusDeadline, leader)
		case <-ticker.C:
		}
	}
}
