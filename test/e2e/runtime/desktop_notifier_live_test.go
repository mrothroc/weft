package runtime

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// bootDesktopNotifications builds a local-worker environment whose PRE-BOOT
// daemon.yaml carries the requested notifications value. It must be written
// before the MCP session starts or the boot read is not the thing under test.
func bootDesktopNotifications(t *testing.T, desktop string) (*e2eutil.LocalWorkerEnv, string) {
	t.Helper()

	env := e2eutil.NewLocalWorkerEnvWithDaemonConfig(t, 0, e2eutil.WorkerConfigYAML()+"notifications:\n  desktop: "+desktop+"\n")
	env.WriteSingleStageWorkflow(t)

	binDir := filepath.Join(env.Root, "bin")
	notifyLog := filepath.Join(env.Root, "notify.log")
	e2eutil.WriteNotifyShim(t, filepath.Join(binDir, "osascript"), notifyLog)
	e2eutil.WriteNotifyShim(t, filepath.Join(binDir, "notify-send"), notifyLog)

	return env, notifyLog
}

// runTaskToTerminal creates a task through the live session, enqueues it,
// starts the worker, waits for a terminal status and stops the worker.
func runTaskToTerminal(t *testing.T, env *e2eutil.LocalWorkerEnv, projectID, title string) string {
	t.Helper()
	task := env.CreateTask(t, projectID, title, "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, task, "codex")
	_, stopWorker := afStartWorker(t, env)
	defer stopWorker()
	env.WaitForTask(t, task, func(task e2eutil.DBTask) bool { return task.Status == "completed" || task.Status == "failed" }, e2eutil.WorkerTerminalTimeout)
	return task
}

// TestDesktopNotifierEnableAfterBoot is the AC1 positive control: a
// daemon.yaml that enables desktop notifications AFTER the MCP session started
// must be observed WITHOUT restarting MCP.
func TestDesktopNotifierEnableAfterBoot(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("desktop notification shim is only exercised on darwin/linux, got %s", runtime.GOOS)
	}

	env, notifyLog := bootDesktopNotifications(t, "false")
	project := env.CreateProject(t, "notifier enable after boot")

	// Arm B1: boot-disabled. A terminal task must NOT notify.
	disabledTask := runTaskToTerminal(t, env, project, "notify-boot-disabled")
	e2eutil.WaitForNotifyMatching(t, notifyLog, false, []string{"notify-boot-disabled", disabledTask}, 2*time.Second)

	// Flip the config mid-session; the session is NOT restarted.
	e2eutil.WriteDaemonNotifications(t, env.Root, "true")

	// Arm B2: the SAME session must now notify for a NEW task.
	enabledTask := runTaskToTerminal(t, env, project, "notify-enabled-after-boot")
	e2eutil.WaitForNotifyMatching(t, notifyLog, true, []string{"notify-enabled-after-boot", enabledTask}, e2eutil.WorkerTerminalTimeout)

	// A notification for the FIRST (disabled) task must never have appeared.
	for _, line := range e2eutil.ReadNotifyLog(t, notifyLog) {
		if strings.Contains(line, "notify-boot-disabled") || strings.Contains(line, disabledTask) {
			t.Fatalf("STALE_BOOT_GATE: notified for the task dispatched while desktop was disabled: %s", line)
		}
	}
}

// TestDesktopNotifierDisableAfterBoot is the reverse direction: a session
// booted with notifications enabled must stop notifying once the operator
// disables them mid-session.
func TestDesktopNotifierDisableAfterBoot(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("desktop notification shim is only exercised on darwin/linux, got %s", runtime.GOOS)
	}

	env, notifyLog := bootDesktopNotifications(t, "true")
	project := env.CreateProject(t, "notifier disable after boot")

	// Arm C1: boot-enabled. A terminal task MUST notify.
	firstTask := runTaskToTerminal(t, env, project, "notify-boot-enabled")
	e2eutil.WaitForNotifyMatching(t, notifyLog, true, []string{"notify-boot-enabled", firstTask}, e2eutil.WorkerTerminalTimeout)

	// Flip the config mid-session; the session is NOT restarted.
	e2eutil.WriteDaemonNotifications(t, env.Root, "false")

	// Arm C2: the SAME session must NOT notify for a NEW task.
	secondTask := runTaskToTerminal(t, env, project, "notify-disabled-after-boot")
	e2eutil.WaitForNotifyMatching(t, notifyLog, false, []string{"notify-disabled-after-boot", secondTask}, 2*time.Second)

	// And a notification for the second task must never appear at all.
	for _, line := range e2eutil.ReadNotifyLog(t, notifyLog) {
		if strings.Contains(line, "notify-disabled-after-boot") || strings.Contains(line, secondTask) {
			t.Fatalf("STALE_BOOT_SNAPSHOT: notified for the task dispatched after desktop was disabled: %s", line)
		}
	}
}
