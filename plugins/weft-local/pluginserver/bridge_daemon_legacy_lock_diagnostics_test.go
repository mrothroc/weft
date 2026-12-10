package pluginserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

func TestDaemonWorker_LegacyTerminalRefusalReturnsAndLogsRecovery(t *testing.T) {
	// AC 9 legacy control: automatic regrant is only promised by an
	// undeclared provider. Declared crash grants instead remain held.

	for _, kind := range []string{"complete", "escalate"} {
		t.Run(kind, func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
			f.lock()
			if kind == "complete" {
				f.enterCheckedWork()
			}
			// Historical checkpoint holders have no durable acquisition record.
			if _, err := f.store.DB().Exec(`DELETE FROM task_completion_locks WHERE task_id=?`, f.taskID); err != nil {
				t.Fatal(err)
			}
			f.b.mu.Lock()
			c := f.b.executions[f.lease.ExecutionID]
			c.lockHeld = false
			f.b.executions[f.lease.ExecutionID] = c
			f.b.mu.Unlock()
			before, queue := f.read("get"), f.read("list_queue")
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			err := f.report(t.Context(), kind)
			if err == nil {
				t.Fatal("legacy terminal refusal silently committed")
			}
			path, pathErr := filepath.EvalSymlinks(filepath.Join(f.root, "escalate-crash.db"))
			if pathErr != nil {
				t.Fatal(pathErr)
			}
			command, renderErr := legacyCompletionLockCommand(path, f.root, f.taskID, "worker", fmt.Sprintf("uid:%d", os.Geteuid()))
			if renderErr != nil {
				t.Fatal(renderErr)
			}
			if !strings.Contains(err.Error(), command) || !strings.Contains(err.Error(), f.taskID) || !strings.Contains(err.Error(), `"worker"`) {
				t.Fatal("legacy terminal refusal omitted rendered recovery command")
			}
			found := 0
			for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
				if line == "" {
					continue
				}
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatal(err)
				}
				if entry["msg"] != "legacy completion lock refused terminal report" {
					continue
				}
				found++
				t.Logf("diagnostic: %s", line)
				if entry["level"] != "WARN" || entry["task_id"] != f.taskID || entry["holder"] != "worker" || entry["refusal"] != err.Error() {
					t.Fatal("legacy terminal refusal log omitted task, holder or rendered recovery command")
				}
			}
			if found != 1 {
				t.Fatalf("legacy terminal refusal was not logged exactly once: got %d", found)
			}
			if !bytes.Equal(f.read("get"), before) || !bytes.Equal(f.read("list_queue"), queue) {
				t.Fatal("logged legacy terminal refusal changed task or queue")
			}
		})
	}
}

func TestDaemonWorker_LegacyCompletionLocksReportedOncePerRegistration(t *testing.T) {
	// AC 9 legacy control: automatic regrant is only promised by an
	// undeclared provider. Declared crash grants instead remain held.

	for _, count := range []int{0, 2} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
			f.lock()
			for i := 0; i < count; i++ {
				if _, err := f.store.DB().Exec(`INSERT INTO tasks(id,project_id,title,status,priority,created_at,updated_at,locked_by) SELECT ?,project_id,title,'todo',priority,created_at,updated_at,'retired' FROM tasks WHERE id=?`, fmt.Sprintf("legacy-%d", i), f.taskID); err != nil {
					t.Fatal(err)
				}
			}
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			for registration := 0; registration < 2; registration++ {
				logs.Reset()
				redispatchRaceMustCall(t, f.b.handleRegister, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: f.b.snapshotBinding().engines, WorkerID: "worker", Labels: map[string]string{worker.ProjectRootLabel: f.root}}})
				found := 0
				for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
					if line == "" {
						continue
					}
					var entry map[string]any
					if err := json.Unmarshal([]byte(line), &entry); err != nil {
						t.Fatal(err)
					}
					if entry["msg"] != "legacy completion locks require operator recovery" {
						continue
					}
					found++
					t.Logf("diagnostic: %s", line)
					command, ok := entry["inspection"].(string)
					if entry["count"] != float64(count) || entry["phase"] != "worker_registration" || !ok || !strings.Contains(command, "tasks get --task-id") || strings.Contains(command, "sqlite3") {
						t.Fatal("worker legacy warning omitted count or weft inspection command")
					}
					for i := 0; i < count; i++ {
						if !strings.Contains(command, fmt.Sprintf("legacy-%d", i)) {
							t.Fatal("worker legacy warning omitted an inspectable task")
						}
					}
				}
				want := 0
				if count > 0 {
					want = 1
				}
				if found != want {
					t.Fatalf("worker registration did not report exactly one legacy warning: got %d want %d", found, want)
				}
			}
		})
	}
}

func TestDaemonWorker_LegacyDiagnosticFailureDoesNotRefuseRegistration(t *testing.T) {
	// AC 9 legacy control: automatic regrant is only promised by an
	// undeclared provider. Declared crash grants instead remain held.

	f := newTerminalLockFixture(t, newExecutionMutationAudit(), false)
	if _, err := f.store.DB().Exec(`DROP TABLE task_completion_locks`); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	if _, err := f.b.handleRegister(t.Context(), redispatchRaceJSON(t, daemonproto.WorkerRegisterParams{Identity: worker.WorkerIdentity{Engines: f.b.snapshotBinding().engines, WorkerID: "worker", Labels: map[string]string{worker.ProjectRootLabel: f.root}}})); err != nil {
		t.Fatalf("legacy diagnostic refused worker registration: %v", err)
	}
	found := false
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatal(err)
		}
		if entry["msg"] == "legacy completion-lock diagnostic unavailable" && entry["level"] == "DEBUG" && entry["phase"] == "worker_registration" {
			found = true
		}
	}
	if !found {
		t.Fatal("forced legacy count failure was not best-effort at registration")
	}
}
