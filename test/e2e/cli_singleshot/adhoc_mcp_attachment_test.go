//go:build darwin || linux

package cli_singleshot

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/internal/daemon/adhoclease"
	"wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
	hostmcp "wefthq.dev/weft/internal/mcp"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestAdhocReferenceTaskbackedMCPFirstUseSameSession(t *testing.T) {
	for _, mode := range []string{"first-use", "already-enrolled"} {
		t.Run(mode, func(t *testing.T) {
			f := newSingleShotFixture(t, true)
			t.Setenv("HOME", f.home)
			t.Setenv(runtimepath.AuthorityEnv, filepath.Join(f.home, "independent-authorities"))
			f.env = singleShotEnv(f.env, runtimepath.AuthorityEnv+"="+filepath.Join(f.home, "independent-authorities"))
			journalPath := filepath.Join(f.root, ".weft", "daemon.db")
			if mode == "already-enrolled" {
				journal := admissionstore.New(journalPath)
				if err := journal.Initialize(t.Context()); err != nil {
					t.Fatal(err)
				}
				layout, err := runtimepath.Resolve(f.runtime, f.home)
				if err != nil {
					t.Fatal(err)
				}
				cfg, err := journal.AdhocConfig(t.Context(), layout, runtimepath.Capture())
				if err != nil {
					t.Fatal(err)
				}
				authority, err := adhoclease.Open(t.Context(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				if err = authority.Close(); err != nil {
					t.Fatal(err)
				}
			} else if _, err := os.Stat(journalPath); !os.IsNotExist(err) {
				t.Fatalf("ordinary fixture boot created authority: %v", err)
			}
			f.captureProvider(t)
			starts := filepath.Join(f.evidence, "provider-starts")
			binary := filepath.Join(f.home, ".weft", "plugins", "weft-local", "bin", "weft-local")
			script, err := os.ReadFile(binary)
			if err != nil {
				t.Fatal(err)
			}
			script = []byte(strings.Replace(string(script), "#!/bin/sh\n", "#!/bin/sh\nprintf '%s\\n' \"$$\" >> "+singleShotShellQuote(starts)+"\n", 1))
			directory, err := os.OpenRoot(filepath.Dir(binary))
			if err != nil {
				t.Fatal(err)
			}
			file, err := directory.OpenFile(filepath.Base(binary), os.O_WRONLY|os.O_TRUNC, 0700)
			if err != nil {
				t.Fatal(errors.Join(err, directory.Close()))
			}
			_, writeErr := file.Write(script)
			if err = errors.Join(writeErr, file.Close(), directory.Close()); err != nil {
				t.Fatal(err)
			}
			session := e2eutil.StartMCPWithBinary(t, e2eutil.HeadBinary(t, "adhoc MCP attachment"), f.db, f.root, f.env...)
			catalog := session.Send("tools/list", nil)
			if catalog.Error != nil {
				t.Fatalf("tools/list: %s", catalog.Error)
			}
			raw := session.CallTool("projects", map[string]any{"action": "list"})
			if result := e2eutil.ParseToolResult(t, raw); result.IsError {
				t.Fatalf("ordinary MCP read failed: %s", raw)
			}
			if mode == "first-use" {
				if _, err = os.Stat(journalPath); !os.IsNotExist(err) {
					t.Fatalf("ordinary MCP boot created authority: %v", err)
				}
			}
			initial, err := os.ReadFile(starts)
			if err != nil || len(strings.Fields(string(initial))) != 1 {
				t.Fatalf("provider did not start once: %s %v", initial, err)
			}
			// Replacement bytes at the same pathname cannot induce another session.
			singleShotWrite(t, binary, "#!/bin/sh\nprintf B >> "+singleShotShellQuote(starts)+"\nexit 29\n", 0700)
			raw = session.CallTool("daemon", map[string]any{"action": "enqueue", "placement": "adhoc", "task_id": f.task, "executor": "pi", "model": "fixture-model", "root": f.root})
			result := e2eutil.ParseToolResult(t, raw)
			if result.IsError {
				observed, readErr := os.ReadFile(starts)
				t.Fatalf("task-backed MCP activation failed: %s; provider starts=%s read_error=%v", raw, observed, readErr)
			}
			var outcome hostmcp.AdhocDispatchResult
			if err = json.Unmarshal([]byte(e2eutil.ToolText(t, raw)), &outcome); err != nil {
				t.Fatal(err)
			}
			if outcome.Status != "completed" || outcome.Observation == nil || !outcome.Observation.Terminal.Confirmed || outcome.Result == nil {
				t.Fatalf("missing confirmed MCP result: %+v", outcome)
			}
			after, err := os.ReadFile(starts)
			if err != nil || string(after) != string(initial) {
				t.Fatalf("issuer attachment spawned/replaced provider: %s %v", after, err)
			}
			requests, err := os.ReadFile(filepath.Join(f.evidence, "requests"))
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(requests), "task_adhoc_attach") || !strings.Contains(string(requests), "task_adhoc_reserve") {
				t.Fatal("no authenticated lazy attachment and effect on existing transport")
			}
			if err = session.CloseAndReap(10 * time.Second); err != nil {
				t.Fatal(err)
			}
			db := e2eutil.OpenCapstoneDBReadOnly(t, f.db)
			var guards int
			if err = db.QueryRow(`SELECT count(*) FROM adhoc_task_guards WHERE task_id=?`, f.task).Scan(&guards); err != nil || guards != 0 {
				t.Fatalf("released guard remains: %d %v", guards, err)
			}
		})
	}
}
