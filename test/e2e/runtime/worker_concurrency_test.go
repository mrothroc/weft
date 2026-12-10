package runtime

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

// TestWorkerConfiguredConcurrency observes real lease ownership while executor
// barriers hold work open. Only the executor process is a fixture.
func TestWorkerConfiguredConcurrency(t *testing.T) {
	entriesForRoot := func(t *testing.T, home, root string) []runtimeregistry.Entry {
		t.Helper()
		registry, err := runtimeregistry.NewAt(e2eutil.WorkerRuntime(t, home, e2eutil.BuildTestEnv(home, "")).Workers())
		if err != nil {
			t.Fatal(err)
		}
		entries, err := registry.List()
		if err != nil {
			t.Fatal(err)
		}
		canonicalRoot, err := filepath.EvalSymlinks(root)
		if err != nil {
			t.Fatal(err)
		}
		var matches []runtimeregistry.Entry
		for _, entry := range entries {
			entryRoot, err := filepath.EvalSymlinks(entry.ProjectRoot)
			if err != nil {
				t.Fatalf("resolve registered worker project root: %v", err)
			}
			if entryRoot == canonicalRoot {
				matches = append(matches, entry)
			}
		}
		return matches
	}
	for _, tc := range []struct {
		name                string
		global, limit, want int
		persistent          bool
	}{
		{"ephemeral_two", 3, 2, 2, false},
		{"ephemeral_one", 1, 1, 1, false},
		{"persistent_parallel", 2, 2, 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := fmt.Sprintf("max_concurrent: %d\nexecutors:\n  - name: codex\n    adapter: codex\n    max_concurrent: %d\nworker:\n  poll_interval: 50ms\n  backoff_max: 100ms\n", tc.global, tc.limit)
			env := e2eutil.NewLocalWorkerEnvWithDaemonConfig(t, 0, cfg, "WEFT_BUNDLED_PLUGIN_CACHE=")
			env.WriteSingleStageWorkflow(t)
			if tc.persistent {
				cmd := exec.Command("git", "init", "-q", env.Root)
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git fixture: %v\n%s", err, out)
				}
				cmd = exec.Command("git", "-C", env.Root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-m", "initial")
				if out, err := cmd.CombinedOutput(); err != nil {
					t.Fatalf("git fixture commit: %v\n%s", err, out)
				}
			}
			barrier := filepath.Join(env.Root, "barriers")
			if err := os.Mkdir(barrier, 0700); err != nil {
				t.Fatal(err)
			}
			const shim = e2eutil.WorkerConcurrencyEngineScript
			if err := os.WriteFile(filepath.Join(env.Root, "bin", "codex"), []byte(shim), 0700); err != nil {
				t.Fatal(err)
			}
			binary := e2eutil.ResolveCapstoneBinary(t).Binary
			spool := e2eutil.InstallWorkerConcurrencyDiagnostics(t, env)
			stderr, stop := e2eutil.AFStartWorkerWithBinary(t, binary, env.Root, e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv, "WEFT_LOG_LEVEL=INFO", "E2E_ENGINE_BARRIER="+barrier, "E2E_ENGINE_EXEC_LOG="+env.ExecLog, "E2E_ENGINE_WORKTREE_MARKER=0"))
			unexpected := make(map[string]string)
			release := func(path string) {
				t.Helper()
				if err := os.WriteFile(path, nil, 0600); err != nil {
					t.Error(err)
				}
			}
			// Join the existing producers before reading their final diagnostics.
			// The fixture's earlier stop cleanup is idempotent.
			t.Cleanup(func() {
				release(filepath.Join(barrier, "release-all"))
				stop()
				if t.Failed() {
					e2eutil.LogWorkerConcurrencyFailure(t, env, spool, stderr, unexpected)
				}
			})
			entries, err := os.ReadDir(e2eutil.WorkerRuntime(t, env.Home, e2eutil.BuildTestEnv(env.Home, "")).Workers())
			if err != nil {
				t.Fatal(err)
			}
			owner := ""
			for _, entry := range entries {
				if strings.HasSuffix(entry.Name(), ".json") {
					owner = strings.TrimSuffix(entry.Name(), ".json")
				}
			}
			if owner == "" {
				t.Fatal("worker runtime identity missing")
			}
			if tc.persistent {
				entries := entriesForRoot(t, env.Home, env.Root)
				if len(entries) != 1 || entries[0].WorkerID != owner {
					t.Fatalf("admitted worker missing from runtime registry: %v, want %q", entries, owner)
				}
			}
			project := env.CreateProject(t, "Concurrent worker")
			for i := 0; i < tc.want+1; i++ {
				id := env.CreateTask(t, project, fmt.Sprintf("lease %d", i), "LOCAL_WORKER_SUCCESS")
				env.EnqueueTask(t, id, "codex")
			}
			read := func() (int, int, int) {
				t.Helper()
				rows, err := env.DB.Query("SELECT id, task_id, status, leased_by FROM task_queue")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = rows.Close() }()
				leased, pending, completed := 0, 0, 0
				for rows.Next() {
					var row, task, status string
					var by sql.NullString
					if err := rows.Scan(&row, &task, &status, &by); err != nil {
						t.Fatal(err)
					}
					switch status {
					case "leased":
						leased++
						if by.String != owner {
							t.Fatalf("lease owner = %q, want %q", by.String, owner)
						}
					case "pending":
						pending++
					case "completed":
						completed++
					default:
						unexpected[row] = task
						t.Fatalf("unexpected queue status %q", status)
					}
				}
				if err := rows.Err(); err != nil {
					t.Fatal(err)
				}
				if leased > tc.want {
					t.Fatalf("%s concurrent lease limit exceeded: got %d, want <= %d", tc.name, leased, tc.want)
				}
				return leased, pending, completed
			}
			invocations := func() []string {
				t.Helper()
				dirs, err := filepath.Glob(filepath.Join(barrier, "inv.*"))
				if err != nil {
					t.Fatal(err)
				}
				var ready []string
				for _, dir := range dirs {
					if _, err := os.Stat(filepath.Join(dir, "ready")); err == nil {
						ready = append(ready, dir)
					}
				}
				return ready
			}
			wait := func(label string, condition func() bool) {
				t.Helper()
				deadline := time.Now().Add(e2eutil.WorkerTerminalTimeout)
				for time.Now().Before(deadline) {
					if condition() {
						return
					}
					time.Sleep(25 * time.Millisecond)
				}
				l, p, c := read()
				t.Fatalf("%s: concurrent lease plateau: got %d, want %d (pending=%d completed=%d)", label, l, tc.want, p, c)
			}
			wait("initial admission", func() bool { l, p, _ := read(); return l == tc.want && p == 1 && len(invocations()) == tc.want })
			held := invocations()
			seenRoots := map[string]bool{}
			seenGitDirs, seenIndexes := map[string]bool{}, map[string]bool{}
			heldLeases := map[string]struct{ row, generation string }{}
			if tc.persistent {
				rows, err := env.DB.Query("SELECT id, task_id, lease_generation FROM task_queue WHERE status='leased'")
				if err != nil {
					t.Fatal(err)
				}
				for rows.Next() {
					var row, task, generation string
					if err := rows.Scan(&row, &task, &generation); err != nil {
						_ = rows.Close()
						t.Fatal(err)
					}
					heldLeases[task] = struct{ row, generation string }{row, generation}
				}
				rowErr, closeErr := rows.Err(), rows.Close()
				if rowErr != nil || closeErr != nil {
					t.Fatalf("held leases: %v %v", rowErr, closeErr)
				}
			}
			for _, dir := range held {
				marker, err := os.ReadFile(filepath.Join(dir, "invocation-marker"))
				if err != nil || strings.TrimSpace(string(marker)) != dir {
					t.Fatalf("invocation marker for %q: %q (%v)", dir, marker, err)
				}
				data, err := os.ReadFile(filepath.Join(dir, "cwd"))
				if err != nil {
					t.Fatal(err)
				}
				cwd := strings.TrimSpace(string(data))
				canonical, err := filepath.EvalSymlinks(env.Root)
				if err != nil {
					t.Fatal(err)
				}
				if cwd == canonical || seenRoots[cwd] {
					t.Fatalf("worker workspaces not isolated: %q", cwd)
				}
				if tc.persistent {
					home, err := filepath.EvalSymlinks(env.Home)
					if err != nil {
						t.Fatal(err)
					}
					base := e2eutil.WorkerRuntime(t, home, e2eutil.BuildTestEnv(home, "")).Workspaces()
					rel, err := filepath.Rel(base, cwd)
					if err != nil || !filepath.IsLocal(rel) || rel == "." {
						t.Fatalf("persistent lease cwd %q is outside managed base %q", cwd, base)
					}
					git := func(root string, args ...string) string {
						t.Helper()
						ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
						defer cancel()
						cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
						out, err := cmd.CombinedOutput()
						if err != nil {
							t.Fatalf("managed worktree git %v: %v %s", args, err, out)
						}
						return strings.TrimSpace(string(out))
					}
					gitdir := git(cwd, "rev-parse", "--absolute-git-dir")
					index := git(cwd, "rev-parse", "--path-format=absolute", "--git-path", "index")
					if seenGitDirs[gitdir] || seenIndexes[index] {
						t.Fatal("managed leases share a Git directory or index")
					}
					seenGitDirs[gitdir], seenIndexes[index] = true, true
					if git(cwd, "rev-parse", "--path-format=absolute", "--git-common-dir") != git(env.Root, "rev-parse", "--path-format=absolute", "--git-common-dir") {
						t.Fatal("managed worktree does not belong to source repository")
					}
					recordBytes, err := os.ReadFile(filepath.Join(filepath.Dir(cwd), "record.json")) // #nosec G703 -- the managed cwd was checked beneath the fixture's private t.TempDir runtime base.
					if err != nil {
						t.Fatal(err)
					}
					var record executor.WorktreeRecord
					if err := json.Unmarshal(recordBytes, &record); err != nil {
						t.Fatal(err)
					}
					lease, ok := heldLeases[record.TaskID]
					if !ok || record.RootDir != cwd || record.SourceRoot != filepath.ToSlash(canonical) || record.LeaseToken != lease.row || record.LeaseGeneration != lease.generation || record.BaseCommit != git(cwd, "rev-parse", "HEAD") {
						t.Fatalf("managed worktree identity does not match held lease: record=%+v lease=%+v", record, lease)
					}
					delete(heldLeases, record.TaskID)
				}
				seenRoots[cwd] = true
			}
			if tc.persistent && len(heldLeases) != 0 {
				t.Fatal("held lease has no distinct managed worktree")
			}
			// Ten maximum-backoff periods with all barriers closed, plus a full drain.
			until := time.Now().Add(time.Second)
			for time.Now().Before(until) {
				l, p, _ := read()
				if l != tc.want || p != 1 {
					t.Fatalf("held lease plateau changed: leased=%d pending=%d", l, p)
				}
				time.Sleep(25 * time.Millisecond)
			}
			release(filepath.Join(held[0], "release"))
			wait("replacement admission", func() bool {
				l, p, c := read()
				return l == tc.want && p == 0 && c == 1 && len(invocations()) == tc.want+1
			})
			release(filepath.Join(barrier, "release-all"))
			wait("drain", func() bool { _, _, c := read(); return c == tc.want+1 })
			stop()
			data, err := os.ReadFile(env.ExecLog)
			if err != nil {
				t.Fatal(err)
			}
			active, peak := 0, 0
			for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
				switch {
				case strings.HasPrefix(line, "start "):
					active++
					peak = max(peak, active)
				case strings.HasPrefix(line, "end "):
					active--
				default:
					t.Fatalf("unexpected executor event %q", line)
				}
				if active < 0 || active > tc.want {
					t.Fatalf("executor overlap = %d, want 0..%d", active, tc.want)
				}
			}
			if active != 0 || peak != tc.want {
				t.Fatalf("executor drain: active=%d peak=%d, want 0/%d", active, peak, tc.want)
			}
			if tc.persistent {
				data, err := os.ReadFile(stderr) // #nosec G703 -- AFStartWorkerWithBinary creates this stderr log beneath NewLocalWorkerEnvWithDaemonConfig's t.TempDir root.
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(data), "worker concurrency configured") {
					t.Fatalf("worker slog capture missing concurrency diagnostic: %s", data)
				}
				if strings.Contains(string(data), "WORKER_PERSISTENT_PROJECT_SERIALIZED") || strings.Contains(string(data), "persistent_project_serialized") {
					t.Fatalf("unexpected WORKER_PERSISTENT_PROJECT_SERIALIZED: %s", data)
				}
			}
		})
	}
	t.Run("persistent_invalid_git_refused", func(t *testing.T) {
		for _, kind := range []string{"invalid-git", "unborn"} {
			t.Run(kind, func(t *testing.T) {
				env := e2eutil.NewLocalWorkerEnvWithDaemonConfig(t, 0, "max_concurrent: 2\nexecutors:\n  - name: codex\n    adapter: codex\n    max_concurrent: 2\n")
				if kind == "unborn" {
					if out, err := exec.Command("git", "init", "-q", env.Root).CombinedOutput(); err != nil {
						t.Fatalf("git init: %v %s", err, out)
					}
				} else if err := os.WriteFile(filepath.Join(env.Root, ".git"), []byte("gitdir: nonexistent\n"), 0600); err != nil {
					t.Fatal(err)
				}
				binary := e2eutil.ResolveCapstoneBinary(t).Binary
				ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, binary, "worker", "start", "--silent", "--quiet") // #nosec G702 -- the assembled test binary is selected by the harness or its explicit binary override.
				cmd.Dir, cmd.Env = env.Root, e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv)
				out, err := cmd.CombinedOutput()
				if err == nil || !strings.Contains(string(out), "select worker workspace") {
					t.Fatalf("unavailable persistent workspace admitted: %v %s", err, out)
				}
				if kind == "unborn" && !strings.Contains(string(out), "needs at least one commit") {
					t.Fatalf("unborn startup refusal missing: %s", out)
				}
				if kind == "invalid-git" && strings.Contains(string(out), "at least one commit") {
					t.Fatalf("invalid repository refusal suggests a missing commit: %s", out)
				}
				if entries := entriesForRoot(t, env.Home, env.Root); len(entries) != 0 {
					t.Fatalf("refused worker published readiness: %v", entries)
				}
			})
		}
	})

}
