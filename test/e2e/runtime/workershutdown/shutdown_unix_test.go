//go:build unix

package workershutdown

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestForegroundWorkerGroupInterruptDrains(t *testing.T) {
	t.Run("prepared-terminal", func(t *testing.T) {
		env := newEnv(t)
		workflow := "process: {name: shutdown}\ninitial: in_progress\nstates:\n - {name: in_progress, executor_action: execute}\n - {name: completed, terminal: true, terminal_kind: success}\ntransitions:\n - {from: in_progress, to: [completed]}\n"
		write(t, filepath.Join(env.Root, ".weft/process.yaml"), []byte(workflow))
		barrier := installRelay(t, env)
		f := start(t, env)
		children := pluginChildren(t, f.cmd.Process.Pid)
		project := env.CreateProject(t, "foreground shutdown")
		task := env.CreateTask(t, project, "prepared delivery", "LOCAL_WORKER_SUCCESS")
		env.EnqueueTask(t, task, "codex")
		var spec string
		if err := env.DB.QueryRow("SELECT task_spec FROM task_queue WHERE task_id = ?", task).Scan(&spec); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(spec, "shutdown") {
			t.Fatal("dispatch did not select the fixture workflow")
		}
		e2eutil.WorkerConcurrencyWait(t, "terminal request never reached relay", func() bool { return exists(filepath.Join(barrier, "terminal-held")) })
		if !strings.Contains(f.stderr.String(), "worker starting") {
			t.Fatal("INFO positive control missing")
		}
		interrupt(t, f)
		e2eutil.WorkerConcurrencyWait(t, "host never began drain", func() bool {
			return strings.Contains(f.stderr.String(), "worker shutting down, waiting for in-flight tasks")
		})
		write(t, filepath.Join(barrier, "release"), []byte("release"))
		joined(t, f)
		if !exists(filepath.Join(barrier, "worker_complete-accepted")) {
			t.Error("prepared terminal report was not accepted during drain")
		}
		if !exists(filepath.Join(barrier, "worker_deregister-accepted")) {
			t.Error("deregistration was not accepted during drain")
		}
		if got := env.GetTask(t, task); got.Status != "completed" {
			t.Errorf("durable task status=%s, want completed", got.Status)
		}
		if status, ok := env.QueueStatus(t, task); !ok || status != "completed" {
			t.Errorf("queue status=%s found=%v", status, ok)
		}
		noPulse(t, env)
		requireGone(t, children)
	})
	for _, mode := range []string{"idle-group", "pid-stop"} {
		t.Run(mode, func(t *testing.T) {
			env := newEnv(t)
			f := start(t, env)
			if mode == "idle-group" {
				interrupt(t, f)
			} else {
				cmd := exec.Command(e2eutil.HeadBinary(t, "worker stop --all"), "worker", "stop", "--all")
				cmd.Dir = env.Root
				cmd.Env = f.cmd.Env
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("worker stop: %v %s", err, out)
				}
			}
			joined(t, f)
			noPulse(t, env)
		})
	}
}

func TestWorkerHostSIGKILLTerminatesPlugin(t *testing.T) {
	env := newEnv(t)
	f := start(t, env)
	ids := pluginChildren(t, f.cmd.Process.Pid)
	if err := f.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-f.done
	if f.wait() == nil {
		t.Fatal("SIGKILL unexpectedly succeeded normally")
	}
	// No rescue cleanup or signal to any child has happened at this point.
	requireGone(t, ids)
}
