package capstones

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	_ "modernc.org/sqlite"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestAACapstone exercises the assembled binary, including plugin discovery and
// storage routing. Each pass owns all its stores, homes and plugin caches.
func TestAACapstone(t *testing.T) {
	repo := e2eutil.FindRepoRoot()
	binary := os.Getenv("WEFT_CAPSTONE_BINARY")
	if binary == "" {
		binary = filepath.Join(t.TempDir(), "weft")
		if err := e2ehost.BuildBinary(t.Context(), repo, binary, nil); err != nil {
			t.Fatal(err)
		}
	}
	if !filepath.IsAbs(binary) {
		t.Fatalf("binary resolution: expected absolute WEFT_CAPSTONE_BINARY, got %q", binary)
	}
	attribution := exec.Command("go", "version", "-m", binary) // #nosec G702 -- binary is the developer-supplied WEFT_CAPSTONE_BINARY harness override or the test-built executable; inspect its build attribution.
	out, err := attribution.CombinedOutput()
	t.Logf("binary attribution: resolved path=%s; %s => %v\n%s", binary, attribution.String(), err, out)
	if err != nil {
		t.Fatalf("binary attribution: expected success, got %v: %s", err, out)
	}
	localBinary := os.Getenv("WEFT_CAPSTONE_LOCAL_BINARY")
	if localBinary == "" {
		localBinary = filepath.Join(repo, "internal/plugin/bundled/staged/weft-local/bin/weft-local")
	}
	localBinary, err = filepath.Abs(localBinary)
	if err != nil {
		t.Fatalf("local binary resolution: %v", err)
	}
	if _, err := os.Stat(localBinary); err != nil { // #nosec G703 -- inspect the developer-supplied WEFT_CAPSTONE_LOCAL_BINARY fixture override or the repository's staged plugin binary.
		t.Fatalf("local binary %s: run make build first: %v", localBinary, err)
	}
	t.Logf("remote fixture local binary: %s", localBinary)

	for _, pass := range []string{"pass1", "pass2"} {
		t.Run(pass, func(t *testing.T) {
			t.Run("workflow", func(t *testing.T) {
				root := aaCapstoneRoot(t)
				run := func(step string, code int, args ...string) aaCapstoneResult {
					return aaCapstoneRun(t, binary, root, step, code, args...)
				}
				dbPath := filepath.Join(root, ".weft", "sdlc.db")
				r := run("01 missing store", 1, "projects", "list")
				r.contains(t, r.stderr, "does not exist and this project is not initialized (no .weft/config.json): run weft init")
				if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
					t.Fatalf("%s: expected %s absent, got stat error %v", r.label, dbPath, err)
				}

				r = run("02 create project", 0, "projects", "create", "--name", "CapstoneProj", "--description", "d", "--priority", "high")
				pid := r.id(t)
				r = run("02 read project", 0, "projects", "list", "--json")
				project := r.item(t, "items", pid)
				r.fields(t, project, map[string]any{"name": "CapstoneProj", "description": "d", "priority": "high"})
				r = run("02 create task", 0, "tasks", "create", "--project-id", pid, "--name", "Original Title", "--description", "desc", "--estimated-hours", "3.5", "--priority", "high")
				tid := r.id(t)
				expected := map[string]any{"project_id": pid, "description": "desc", "estimated_hours": 3.5, "priority": "high"}
				created := r.object(t)
				r.fields(t, created, expected)
				r.fields(t, created, map[string]any{"title": "Original Title"})
				get := func(step string) aaCapstoneResult { return run(step, 0, "tasks", "get", "--task-id", tid) }
				r = get("02 read task")
				read := r.object(t)
				r.fields(t, read, expected)
				r.fields(t, read, map[string]any{"name": "Original Title"})

				for _, rename := range []struct{ flag, value, name string }{
					{"--name", "Renamed A", "Renamed A"},
					{"--json", `{"name":"Renamed B"}`, "Renamed B"},
					{"--update-fields", `{"name":"Renamed C"}`, "Renamed C"},
				} {
					run("03 rename "+rename.flag, 0, "tasks", "update", "--task-id", tid, rename.flag, rename.value)
					r = get("03 read rename " + rename.flag)
					r.fields(t, r.object(t), map[string]any{"name": rename.name})
				}
				// The successful --json rename above is the positive passthrough control.
				r = run("04 refuse unconsumed parameter", 1, "tasks", "update", "--task-id", tid, "--json", `{"project_id":"zzz"}`)
				r.contains(t, r.stdout+r.stderr, `parameter "project_id" is not consumed by this action`)
				r = get("04 read after refusal")
				r.fields(t, r.object(t), map[string]any{"name": "Renamed C", "project_id": pid})

				r = run("05 refuse task MCP argv", 1, "tasks", "action=create", "project_id=x", "name=y")
				r.contains(t, r.stderr, "that is MCP syntax", "weft tasks create", "--project-id")
				r = run("05 refuse project MCP argv", 1, "projects", "action=list")
				r.contains(t, r.stderr, "that is MCP syntax", "weft projects list")
				positional := run("06/07 positional CLI docs", 0, "docs", "get", "release-planning")
				positional.contains(t, positional.stdout, "weft releases ")
				for _, prefix := range []string{"weft releases create --project-id ", "weft releases update --id "} {
					found := false
					for _, line := range strings.Split(positional.stdout, "\n") {
						if strings.HasPrefix(line, prefix) {
							found = true
						}
					}
					if !found {
						t.Fatalf("%s: expected a line starting %q, got %q", positional.label, prefix, positional.stdout)
					}
				}
				if n := strings.Count(positional.stdout, "releases action="); n != 0 {
					t.Fatalf("%s: expected 0 MCP forms, got %d: %q", positional.label, n, positional.stdout)
				}
				flagged := run("07 flagged CLI docs", 0, "docs", "get", "--topic", "release-planning")
				if len(positional.stdout) <= 1000 || positional.stdout != flagged.stdout {
					t.Fatalf("%s versus %s: expected byte-identical bodies longer than 1000 bytes, got lengths %d/%d\npositional=%q\nflagged=%q", positional.label, flagged.label, len(positional.stdout), len(flagged.stdout), positional.stdout, flagged.stdout)
				}

				run("09 claim", 0, "tasks", "claim", "--task-id", tid, "--agent-id", "cap-agent")
				r = get("09 read claim")
				r.fields(t, r.object(t), map[string]any{"status": "claimed", "claimed_by": "cap-agent"})
				run("09 start", 0, "tasks", "update", "--task-id", tid, "--status", "in_progress")
				r = get("09 read start")
				r.fields(t, r.object(t), map[string]any{"status": "in_progress"})
				run("09 complete", 0, "tasks", "complete", "--task-id", tid, "--agent-id", "cap-agent", "--summary", "done by capstone")
				r = get("09 read completion")
				task := r.object(t)
				r.fields(t, task, map[string]any{"status": "completed"})
				if value, ok := task["completed_at"].(string); !ok || value == "" {
					t.Fatalf("%s: expected non-null completed_at timestamp, got %#v", r.label, task["completed_at"])
				}
				r = run("09 read audit", 0, "tasks", "list_status_history", "--task-id", tid)
				completed := 0
				for _, row := range r.rows(t, "history") {
					if row["new_status"] == "completed" {
						completed++
						r.fields(t, row, map[string]any{"old_status": "in_progress", "changed_by": "cap-agent", "change_reason": "done by capstone"})
					}
				}
				if completed != 1 {
					t.Fatalf("%s: expected exactly 1 completed audit row, got %d: %s", r.label, completed, r.stdout)
				}

				alt := filepath.Join(root, "alt", "alt.db")
				if err := os.Mkdir(filepath.Dir(alt), 0700); err != nil {
					t.Fatalf("10A prepare alternate store: %v", err)
				}
				r = run("10A create alternate project", 0, "--db", alt, "projects", "create", "--name", "AltProj", "--description", "x")
				altID := r.id(t)
				r = run("10A read alternate store", 0, "--db", alt, "projects", "list", "--json")
				r.fields(t, r.item(t, "items", altID), map[string]any{"name": "AltProj", "description": "x"})
				r = run("10A read default store", 0, "projects", "list", "--json")
				r.fields(t, r.item(t, "items", pid), map[string]any{"name": "CapstoneProj", "priority": "high"})
				for _, row := range r.rows(t, "items") {
					if row["id"] == altID || row["name"] == "AltProj" {
						t.Fatalf("%s: expected AltProj absent, got %#v", r.label, row)
					}
				}

				// Corrupt only after all lifecycle read-backs have completed.
				r = run("08 create healthy task", 0, "tasks", "create", "--project-id", pid, "--name", "Healthy Row")
				healthyID := r.id(t)
				r = run("08 read healthy task", 0, "tasks", "get", "--task-id", healthyID)
				r.fields(t, r.object(t), map[string]any{"name": "Healthy Row", "project_id": pid})
				aaCapstoneCorruptTimestamp(t, dbPath, tid)
				r = run("08 list with isolation", 0, "tasks", "list", "--project-id", pid, "--json")
				body := r.object(t)
				r.fields(t, body, map[string]any{"isolated_count": float64(1)})
				isolated := r.rows(t, "isolated_tasks")
				if len(isolated) != 1 {
					t.Fatalf("%s: expected 1 isolated task, got %d: %s", r.label, len(isolated), r.stdout)
				}
				r.fields(t, isolated[0], map[string]any{"task_id": tid, "column": "updated_at", "value": "2026-09-16 18:03:54"})
				r.fields(t, r.item(t, "items", healthyID), map[string]any{"name": "Healthy Row", "project_id": pid})
				if recovery, ok := body["recovery"].(string); !ok || recovery == "" {
					t.Fatalf("%s: expected non-empty recovery, got %#v", r.label, body["recovery"])
				}
				r.contains(t, r.stderr, tid, "2026-09-16 18:03:54")
			})
			t.Run("remote_provider", func(t *testing.T) {
				root := aaCapstoneRoot(t)
				manifest := fmt.Sprintf("name: isolated-remote\nversion: 0.1.0\ntransport: stdio\nbinary: %q\ncomponents:\n  storage:\n    enabled: true\n", localBinary)
				aaCapstoneFixture(t, filepath.Join(root, ".weft/plugins/isolated-remote/plugin.yaml"), manifest)
				r := aaCapstoneRun(t, binary, root, "10B remote refuses local store", 1, "--db", filepath.Join(root, "x.db"), "projects", "list")
				r.contains(t, r.stderr, "--db/WEFT_DB", "isolated-remote", "provider configuration and credentials")
			})
			t.Run("discovery", func(t *testing.T) {
				root := aaCapstoneRoot(t)
				aaCapstoneFixture(t, filepath.Join(root, ".weft/plugins/broken/plugin.json"), "not: [valid")
				// A write initializes the missing store and completes app boot; a
				// missing-store read aborts before all discovery passes run.
				r := aaCapstoneRun(t, binary, root, "11 discovery warnings", 0, "-v", "projects", "create", "--name", "P", "--description", "d")
				count := strings.Count(r.stderr, "skipping plugin")
				if count == 0 {
					t.Fatalf("%s: expected >0 skipping plugin warnings; malformed fixture produced none: %q", r.label, r.stderr)
				}
				// Five disk-discovery passes x two scanned directories = ten warnings:
				// authconfig.Load, initPlugins, process-provider discovery, and
				// initCoreMCPTools use DiscoverAllIncludingDisabled (initPlugins via
				// DiscoverEnabled); cluster-gate discovery uses Discover directly.
				// HOME == cwd makes user and project plugin directories the same path.
				// Measured mutation evidence: pre-hoist merge base 91839e9a emits 12,
				// HEAD emits 10; removing the extra all-tier bootstrap pass saved two.
				if count != 10 {
					t.Fatalf("%s: expected 10 skipping plugin warnings (5 passes x 2 dirs; merge base emits 12), got %d: %s", r.label, count, r.stderr)
				}
				pid := r.id(t)
				r = aaCapstoneRun(t, binary, root, "11 read discovery project", 0, "projects", "list", "--json")
				r.fields(t, r.item(t, "items", pid), map[string]any{"name": "P", "description": "d"})
			})
		})
	}
}

func aaCapstoneRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	// The root is a project, but its storage must remain uninitialized.
	if err := os.MkdirAll(filepath.Join(root, ".weft"), 0o755); err != nil {
		t.Fatalf("sandbox setup: expected .weft directory in %s, got %v", root, err)
	}
	e2eutil.MarkProjectInitialized(t, root)
	return root
}

type aaCapstoneResult struct{ label, stdout, stderr string }

func aaCapstoneRun(t *testing.T, binary, root, step string, wantCode int, args ...string) aaCapstoneResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, args...) // #nosec G702 -- execute the developer-selected harness binary or test-built executable with test-controlled CLI arguments in an isolated sandbox.
	cmd.Dir = root
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + root, "WEFT_BUNDLED_PLUGIN_CACHE=" + filepath.Join(root, "cache"), "WEFT_NO_KEYCHAIN=1"}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := -1
	if cmd.ProcessState != nil {
		code = cmd.ProcessState.ExitCode()
	}
	label := fmt.Sprintf("%s: %s", step, cmd.String())
	t.Logf("%s => exit=%d", label, code)
	if ctx.Err() != nil || code != wantCode {
		t.Fatalf("%s: expected exit=%d, got exit=%d err=%v timeout=%v\nstdout=%s\nstderr=%s", label, wantCode, code, err, ctx.Err(), stdout.String(), stderr.String())
	}
	return aaCapstoneResult{label, stdout.String(), stderr.String()}
}

func (r aaCapstoneResult) contains(t *testing.T, actual string, expected ...string) {
	t.Helper()
	for _, value := range expected {
		if !strings.Contains(actual, value) {
			t.Fatalf("%s: expected substring %q, got %q", r.label, value, actual)
		}
	}
}

func (r aaCapstoneResult) object(t *testing.T) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal([]byte(r.stdout), &result); err != nil || result == nil {
		t.Fatalf("%s: expected JSON object, got %q (error=%v)", r.label, r.stdout, err)
	}
	return result
}

func (r aaCapstoneResult) id(t *testing.T) string {
	t.Helper()
	id, ok := r.object(t)["id"].(string)
	if !ok || id == "" {
		t.Fatalf("%s: expected non-empty string id, got %s", r.label, r.stdout)
	}
	return id
}

func (r aaCapstoneResult) fields(t *testing.T, object, expected map[string]any) {
	t.Helper()
	for key, want := range expected {
		if got := object[key]; got != want {
			t.Fatalf("%s: expected %s=%#v, got %#v (object=%#v)", r.label, key, want, got, object)
		}
	}
}

func (r aaCapstoneResult) rows(t *testing.T, key string) []map[string]any {
	t.Helper()
	body := r.object(t)
	if key == "items" {
		if _, ok := body["pagination"].(map[string]any); !ok {
			t.Fatalf("%s: expected pagination object in list envelope, got %s", r.label, r.stdout)
		}
	}
	array, ok := body[key].([]any)
	if !ok {
		t.Fatalf("%s: expected JSON array %s, got %s", r.label, key, r.stdout)
	}
	rows := make([]map[string]any, 0, len(array))
	for i, value := range array {
		row, ok := value.(map[string]any)
		if !ok {
			t.Fatalf("%s: expected %s[%d] object, got %#v", r.label, key, i, value)
		}
		rows = append(rows, row)
	}
	return rows
}

func (r aaCapstoneResult) item(t *testing.T, key, id string) map[string]any {
	t.Helper()
	for _, row := range r.rows(t, key) {
		if row["id"] == id {
			return row
		}
	}
	t.Fatalf("%s: expected %s to contain id=%q, got %s", r.label, key, id, r.stdout)
	return nil
}

func aaCapstoneFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatalf("fixture mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil { // #nosec G703 -- callers construct plugin manifest fixture paths beneath aaCapstoneRoot's t.TempDir().
		t.Fatalf("fixture write %s: %v", path, err)
	}
	actual, err := os.ReadFile(path)
	if err != nil || string(actual) != body {
		t.Fatalf("fixture read %s: expected %q, got %q (error=%v)", path, body, actual, err)
	}
}

func aaCapstoneCorruptTimestamp(t *testing.T, path, id string) {
	t.Helper()
	const value = "2026-09-16 18:03:54"
	const query = "UPDATE tasks SET updated_at=? WHERE id=?"
	label := fmt.Sprintf("08 corrupt timestamp: %s [%q, %q] in %s", query, value, id, path)
	db := e2eutil.OpenCapstoneDB(t, path)
	result, err := db.Exec(query, value, id)
	if err != nil {
		t.Fatalf("%s: expected update success, got %v", label, err)
	}
	count, err := result.RowsAffected()
	if err != nil || count != 1 {
		t.Fatalf("%s: expected 1 affected row, got %d (error=%v)", label, count, err)
	}
	var actual string
	if err := db.QueryRow("SELECT updated_at FROM tasks WHERE id=?", id).Scan(&actual); err != nil || actual != value {
		t.Fatalf("%s: expected read-back %q, got %q (error=%v)", label, value, actual, err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("%s: expected close before CLI, got %v", label, err)
	}
	t.Logf("%s => affected=1; read-back=%q; closed", label, actual)
}
