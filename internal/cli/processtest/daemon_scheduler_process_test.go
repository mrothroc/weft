//go:build darwin || linux

package processtest

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"
	"wefthq.dev/weft/internal/cli"
	"wefthq.dev/weft/internal/executor/executortest"
	"wefthq.dev/weft/internal/testutil/cliartifact"
	"wefthq.dev/weft/internal/testutil/processfixture"
)

func schedulerProcessCommand() (*exec.Cmd, error) {
	self, err := cliartifact.CLIExecutable()
	if err != nil {
		return nil, err
	}
	return cliartifact.InOriginalCLIDir(exec.Command(self, "-test.run=^TestSchedulerProcessHelper$")), nil
}

type schedulerProcess struct {
	cmd   *exec.Cmd
	done  chan error
	ready string
	log   *os.File
}

func startSchedulerProcess(t *testing.T, root, store, mode string) *schedulerProcess {
	t.Helper()
	dir := t.TempDir()
	ready := filepath.Join(dir, "ready")
	log, err := os.Create(filepath.Join(dir, "scheduler.log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd, err := schedulerProcessCommand()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(os.Environ(), "C3B_SCHEDULER_PROCESS="+mode, "C3B_SCHEDULER_ROOT="+root, "C3B_SCHEDULER_READY="+ready, "WEFT_DB="+store)
	cmd.Stdout, cmd.Stderr = log, log
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &schedulerProcess{cmd: cmd, done: make(chan error, 1), ready: ready, log: log}
	go func() { p.done <- cmd.Wait(); close(p.done) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-p.done; _ = log.Close() })
	return p
}

func (p *schedulerProcess) waitReady(t *testing.T) bool {
	t.Helper()
	timer := time.NewTimer(12 * time.Second)
	defer timer.Stop()
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, err := os.Stat(p.ready); err == nil {
			return true
		}
		if _, err := os.Stat(p.ready + ".refused"); err == nil {
			return false
		}
		select {
		case err := <-p.done:
			if _, statErr := os.Stat(p.ready + ".refused"); statErr == nil {
				return false
			}
			data, _ := os.ReadFile(p.log.Name())
			t.Fatalf("scheduler exited before readiness: %v\n%s", err, data)
		case <-timer.C:
			data, _ := os.ReadFile(p.log.Name())
			t.Fatalf("scheduler did not become ready\n%s", data)
		case <-tick.C:
		}
	}
}

func TestSchedulerStart_DeadHolderLockReacquired(t *testing.T) {
	for _, mode := range []string{"exit", "kill", "child-survives-host"} {
		t.Run(mode, func(t *testing.T) {
			isolateScheduler(t)
			root := schedulerTestRoot(t)
			store := filepath.Join(root, ".weft", "sdlc.db")
			helperMode := "hold"
			if mode == "child-survives-host" {
				helperMode = "with-executor"
			}
			a := startSchedulerProcess(t, root, store, helperMode)
			if !a.waitReady(t) {
				t.Fatal("first scheduler refused")
			}
			b := startSchedulerProcess(t, root, store, "hold")
			if b.waitReady(t) {
				t.Fatal("second real scheduler entered while holder alive")
			}
			data, err := os.ReadFile(b.ready + ".refused")
			if err != nil {
				t.Fatal(err)
			}
			var held cli.SchedulerAlreadyRunningError
			if err = json.Unmarshal(data, &held); err != nil {
				t.Fatal(err)
			}
			if held.PIDFile != filepath.Join(root, ".weft", "daemon.pid") || held.LockPath == "" {
				t.Fatalf("typed holder diagnostics: %+v", held)
			}
			switch mode {
			case "child-survives-host":
				data, err = os.ReadFile(a.ready + ".executor")
				if err != nil {
					t.Fatal(err)
				}
				pid, err := strconv.Atoi(string(data))
				if err != nil {
					t.Fatal(err)
				}
				child, err := os.FindProcess(pid)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = child.Kill() }()
				if err = a.cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				<-a.done
				if err = syscall.Kill(pid, 0); err != nil {
					t.Fatalf("executor did not survive host: %v", err)
				}
			case "exit":
				if err = a.cmd.Process.Signal(syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
				if err = <-a.done; err != nil {
					t.Fatal(err)
				}
			default:
				if err = a.cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				<-a.done
			}
			successor := startSchedulerProcess(t, root, store, "hold")
			if !successor.waitReady(t) {
				t.Fatal("dead holder's lock not reacquired")
			}
			if err = successor.cmd.Process.Signal(syscall.SIGTERM); err != nil {
				t.Fatal(err)
			}
			if err = <-successor.done; err != nil {
				t.Fatal(fmt.Errorf("successor exit: %w", err))
			}
		})
	}
}

func TestSchedulerStart_SecondHostCannotRunRecovery(t *testing.T) {
	isolateScheduler(t)
	t.Setenv("USERPROFILE", t.TempDir())
	t.Setenv("WEFT_RUNTIME_DIR", filepath.Join(t.TempDir(), "runtime"))
	root := schedulerTestRoot(t)
	if err := os.WriteFile(filepath.Join(root, ".weft", "process.yaml"), []byte(processfixture.SingleStageProcessYAML), 0600); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(t.TempDir(), "engine")
	executortest.WriteFakeEngine(t, binary, "#!/bin/sh\nexit 0\n")
	cfg := fmt.Sprintf("max_concurrent: 1\ndispatch_interval: 1s\nsession_timeout: 30m\nexecution_timeout: 30s\ndrain_timeout: 1s\nworkspace_policy: shared\nexecutors:\n - name: fixture\n   adapter: pi\n   model: fixture-model\n   binary_path: %q\n   max_concurrent: 1\n", binary)
	if err := os.WriteFile(filepath.Join(root, ".weft", "daemon.yaml"), []byte(cfg), 0600); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(root, ".weft", "sdlc.db")
	t.Setenv("C3B_TASK_STATE", "claimed")
	a := startSchedulerProcess(t, root, store, "claim")
	if !a.waitReady(t) {
		t.Fatal("holder refused")
	}
	// B is an actual timeout-enabled daemon composition. It would select the
	// outstanding occurrence if admitted; root/store ownership must reject it first.
	b := startSchedulerProcess(t, root, store, "recover")
	if b.waitReady(t) {
		t.Fatal("B ran recovery of A's outstanding admitted task")
	}
	if err := syscall.Kill(a.cmd.Process.Pid, 0); err != nil {
		t.Fatalf("A stopped unexpectedly: %v", err)
	}
	if err := a.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	if err := <-a.done; err != nil {
		t.Fatal(err)
	}
}
