package capstones

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func auInit(t *testing.T, binary string) {
	t.Run("sparse", func(t *testing.T) {
		f := e2eutil.NewCLIFixture(t, binary)
		// add-executor requires the engine on PATH, so the fixture supplies its
		// own codex rather than depending on one being installed on the host. It
		// refuses to run, because adding an executor must not invoke it.
		engines := t.TempDir()
		if err := os.WriteFile(filepath.Join(engines, "codex"), []byte("#!/bin/sh\necho 'fixture codex must not be invoked' >&2\nexit 97\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		f.Env = e2eutil.SetEnv(f.Env, "PATH", engines+string(os.PathListSeparator)+os.Getenv("PATH"))
		f.Run(t, "init", "add-executor", "codex")
		var doc map[string]any
		if err := yaml.Unmarshal([]byte(e2eutil.ReadTestFile(t, filepath.Join(f.Root, ".weft", "daemon.yaml"))), &doc); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(doc, map[string]any{"enabled_executors": []any{"codex"}}) {
			t.Errorf("init sparse daemon.yaml boundary: keys=%v enabled_executors type=%T, want only enabled_executors=[codex]", e2eutil.SortedKeys(doc), doc["enabled_executors"])
		}
		t.Log("Public add-executor exercises the shared writer; noninteractive init alone creates no daemon.yaml. TTY prompt interaction is not covered.")
	})
	t.Run("retired_warning", func(t *testing.T) {
		f := e2eutil.NewCLIFixture(t, binary)
		path := filepath.Join(f.Root, ".weft", "daemon.yaml")
		base := "executors:\n  - name: legacy\n    adapter: claude\n    model: claude-sonnet-4-20250514\n    max_concurrent: 1\n"
		want := fmt.Sprintf("WARNING DAEMON_RETIRED_MODEL: %q executor %q model %q matches a retired former host default; it may be a legacy generated value. Configuration left unchanged. Change this model to the supported family alias sonnet, or review custom settings before replacing an uncustomized file with enabled_executors selections. To retain this pin deliberately, set retired_model_acknowledged to %q on this executor.\n", path, "legacy", "claude-sonnet-4-20250514", "claude-sonnet-4-20250514")
		for _, ack := range []string{"", "wrong", "claude-sonnet-4-20250514", ""} {
			body := base
			if ack != "" {
				body += "    retired_model_acknowledged: " + ack + "\n"
			}
			ahWrite(t, path, body)
			r := f.Run(t, "scheduler", "start", "--config", path, "--dry-run", "--silent")
			expected := want
			if ack == "claude-sonnet-4-20250514" {
				expected = ""
			}
			if r.Err != expected {
				t.Errorf("retired-model stderr boundary ack=%q: got %q want %q", ack, r.Err, expected)
			}
			if e2eutil.ReadTestFile(t, path) != body {
				t.Fatal("config load rewrote legacy file")
			}
		}
	})
}

func auNotifier(t *testing.T, binary string) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("HONEST SENTINEL: notifier command shim requires darwin/linux; no real notification invoked")
	}
	for _, boot := range []bool{false, true} {
		t.Run(fmt.Sprintf("boot_%t", boot), func(t *testing.T) {
			f := e2eutil.NewCLIFixture(t, binary)
			binDir := filepath.Join(f.Root, "bin")
			if err := os.MkdirAll(binDir, 0700); err != nil {
				t.Fatal(err)
			}
			log := filepath.Join(f.Root, "notify.log")
			for _, name := range []string{"osascript", "notify-send"} {
				e2eutil.WriteNotifyShim(t, filepath.Join(binDir, name), log)
			}
			e2eutil.WriteFakeCodex(t, filepath.Join(binDir, "codex"))
			f.Env = e2eutil.SetEnv(f.Env, "PATH", binDir+string(os.PathListSeparator)+"/usr/bin:/bin")
			// Resolve in the exact child environment, without invoking either command.
			for _, name := range []string{"osascript", "notify-send"} {
				r := e2eutil.ExecCommand(t, f.Root, f.Env, 5*time.Second, "/bin/sh", "-c", "command -v "+name)
				r.Expect(t, 0)
				if strings.TrimSpace(r.Out) != filepath.Join(binDir, name) {
					t.Fatalf("notifier safety: %s is not first on PATH: %q", name, r.Out)
				}
			}
			e2eutil.WriteDaemonNotifications(t, f.Root, fmt.Sprint(boot))
			e2eutil.WriteUngatedProcess(t, f.Root)
			s := e2eutil.StartMCPWithBinary(t, binary, f.DB, f.Root, f.Env...)
			p := e2eutil.LocalID(t, auMCPObject(t, s, "projects", map[string]any{"action": "create", "name": "AU notifier"}))
			e := &e2eutil.LocalWorkerEnv{Root: f.Root, DBPath: f.DB, MCP: s, DB: e2eutil.OpenCapstoneDB(t, f.DB)}
			pid := s.Cmd.Process.Pid
			terminal := func(title string, want bool) {
				task := e.CreateTask(t, p, title, "LOCAL_WORKER_SUCCESS")
				e2eutil.LocalID(t, map[string]any{"id": task})
				e.EnqueueTask(t, task, "codex")
				_, stop := e2eutil.AFStartWorkerWithBinary(t, binary, f.Root, f.Env)
				// LOCAL_WORKER_SUCCESS with an ungated process must complete; a
				// failure would prove a different cause than the notifier arm.
				e.WaitForTask(t, task, func(task e2eutil.DBTask) bool { return task.Status == "completed" }, e2eutil.WorkerTerminalTimeout)
				stop()
				timeout := 2 * time.Second
				if want {
					timeout = e2eutil.WorkerTerminalTimeout
				}
				e2eutil.WaitForNotifyMatching(t, log, want, []string{title, task}, timeout)
			}
			terminal("before-toggle", boot)
			e2eutil.WriteDaemonNotifications(t, f.Root, fmt.Sprint(!boot))
			terminal("after-toggle", !boot)
			if s.Cmd.Process.Pid != pid {
				t.Fatal("notifier MCP session changed")
			}
			t.Log("Only terminal task state and shim argv are asserted; no real OS banner and no claim beyond the bounded negative window.")
		})
	}
}

func auFreshness(t *testing.T, binary string) {
	t.Run("disabled", func(t *testing.T) {
		f := e2eutil.NewCLIFixture(t, binary)
		s := e2eutil.StartMCPWithBinary(t, binary, f.DB, f.Root, f.Env...)
		m, isError := auRawFreshness(t, s.CallTool("docs", map[string]any{"action": "get", "topic": "agent-onboarding"}))
		if isError {
			t.Fatal("disabled freshness refused docs")
		}
		e2eutil.AssertFields(t, m, map[string]any{"freshness": "disabled", "reason": "staleness_check_disabled"})
	})
	for _, mode := range []string{"replacement", "missing"} {
		t.Run(mode, func(t *testing.T) {
			f := e2eutil.NewCLIFixture(t, binary)
			owned := filepath.Join(f.Root, "weft-copy")
			auCopyBinary(t, binary, owned)
			if auFileSHA256(t, owned) != auFileSHA256(t, binary) {
				t.Fatal("freshness copy differs from selected binary")
			}
			f.Env = e2eutil.SetEnv(f.Env, "WEFT_MCP_DISABLE_STALENESS_CHECK", "")
			s := e2eutil.StartMCPWithBinary(t, owned, f.DB, f.Root, f.Env...)
			// Initial response proves watcher construction; provenance may already refuse.
			auRawFreshness(t, s.CallTool("docs", map[string]any{"action": "get", "topic": "agent-onboarding"}))
			state, reason := "stale", "binary_rebuilt_after_start"
			if mode == "replacement" {
				future := time.Now().Add(5 * time.Second)
				if err := os.Chtimes(owned, future, future); err != nil {
					t.Fatal(err)
				}
			} else {
				state, reason = "unverifiable", "executable_unavailable"
				if err := os.Remove(owned); err != nil {
					t.Fatal(err)
				}
			}
			deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
			for {
				raw := s.CallTool("docs", map[string]any{"action": "get", "topic": "agent-onboarding"})
				m, isError := auRawFreshness(t, raw)
				if m["freshness"] == state && m["reason"] == reason {
					if !isError {
						t.Fatal("freshness refusal missing isError")
					}
					result := e2eutil.ParseToolResult(t, raw)
					body := e2eutil.DecodeObject(t, result.Content[0].Text)
					e2eutil.AssertFields(t, body, map[string]any{"error": "daemon_stale", "freshness": state, "reason": reason})
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("freshness wire boundary: got %s/%s want %s/%s; keys=%v", e2eutil.ScalarText(m["freshness"]), e2eutil.ScalarText(m["reason"]), state, reason, e2eutil.SortedKeys(m))
				}
				time.Sleep(100 * time.Millisecond)
			}
		})
	}
	t.Log("All driven vocabulary checks are expected to pass control and prove no AU runtime change; exhaustive vocabulary is a separate unit sentinel.")
}
