//go:build unix

package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/procidentity"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) {
	if os.Getenv("GO_WEFT_HOST_LOSS_ROLE") != "" || slices.Contains(os.Args, "weft-main-helper") {
		os.Exit(m.Run())
	}
	os.Exit(runtimeenv.Run(m.Run))
}

func TestHostLossProcess(t *testing.T) {
	role := os.Getenv("GO_WEFT_HOST_LOSS_ROLE")
	if role == "" {
		return
	}
	root := os.Getenv("GO_WEFT_HOST_LOSS_ROOT")
	if role == "host" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		child := plugin.NewStdioTransport(exe, "-test.run=^TestHostLossProcess$")
		child.SetEnv("GO_WEFT_HOST_LOSS_ROLE", "child")
		child.SetEnv("GO_WEFT_HOST_LOSS_ROOT", root)
		if err := child.Start(); err != nil {
			t.Fatal(err)
		}
		for {
			time.Sleep(time.Hour)
		}
	}
	err := runWithHost(context.Background(), func(ctx context.Context) error {
		data, err := json.Marshal(os.Getpid())
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(root, "ready"), data, 0600); err != nil { // #nosec G703 -- Parent supplies its test-owned temporary root.
			return err
		}
		// Deliberately ignore stdin EOF and cancellation: only the lifetime watchdog
		// can terminate this busy plugin after a SIGKILL of its serving host.
		for {
			time.Sleep(time.Hour)
		}
	}, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
}

func TestHostSIGKILLStopsBusyPlugin(t *testing.T) {
	root := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	host := exec.Command(exe, "-test.run=^TestHostLossProcess$")
	host.Env = append(os.Environ(), "HOME="+root, "WEFT_HOME="+filepath.Join(root, ".weft"), "GO_WEFT_HOST_LOSS_ROLE=host", "GO_WEFT_HOST_LOSS_ROOT="+root)
	host.Stderr = os.Stderr
	if err := host.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = host.Process.Kill() }()
	var pid int
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for pid == 0 {
		raw, _ := os.ReadFile(filepath.Join(root, "ready"))
		_ = json.Unmarshal(raw, &pid)
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("busy plugin did not initialize")
		}
	}
	var owned execproc.ProcessIdentity
	for _, row := range hostLossCensus(t) {
		if row.PID == pid {
			owned = row
		}
	}
	if owned.Birth == "" || owned.ParentPID != host.Process.Pid {
		t.Fatalf("no verified parent chain: %+v", owned)
	}
	t.Cleanup(func() { _ = (procidentity.ExecutionProbe{}).SignalOwned(context.Background(), owned) })
	if err := host.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := host.Wait(); err == nil {
		t.Fatal("host SIGKILL did not fail")
	}
	observation := time.NewTimer(10 * time.Second)
	defer observation.Stop()
	for {
		live := false
		for _, row := range hostLossCensus(t) {
			if row.PID == pid {
				if row.Birth != owned.Birth {
					t.Fatal("PID birth conflict")
				}
				live = !row.Zombie
			}
		}
		if !live {
			return
		}
		select {
		case <-tick.C:
		case <-observation.C:
			t.Fatal("host SIGKILL left the busy plugin running")
		}
	}
}
func hostLossCensus(t *testing.T) []execproc.ProcessIdentity {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	rows, err := (procidentity.ExecutionProbe{}).Census(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}
