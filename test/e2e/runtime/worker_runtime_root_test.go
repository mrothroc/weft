package runtime

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/internal/worker/logsink"
	"wefthq.dev/weft/internal/worker/runtimepath"
	"wefthq.dev/weft/internal/worker/runtimeregistry"
	"wefthq.dev/weft/internal/worker/workerscope"
	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestWorkerRuntimeOverrideDetachedIsolation(t *testing.T) {
	fixture := newRuntimeDetachedFixture(t)
	env, layout := fixture.env, fixture.layout
	fixture.assertSeparatePreparationHome(t)
	inspection := seedRuntimeInspectionWorktree(t, fixture)
	project := env.CreateProject(t, "Runtime isolation")
	task := env.CreateTask(t, project, "Hold a real runtime lease", "LOCAL_WORKER_SUCCESS")
	env.EnqueueTask(t, task, "codex")
	// MCP preparation necessarily materializes a cache. Remove our private cache
	// before starting the detached binary, so the worker command must extract cold.
	if err := os.RemoveAll(layout.BundledCache()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(layout.BundledCache()); !os.IsNotExist(err) {
		t.Fatalf("cold-cache prerequisite: %v", err)
	}
	if reports, err := os.ReadDir(layout.PruneReports()); !os.IsNotExist(err) && (err != nil || len(reports) != 0) {
		t.Fatalf("prune report existed before detached start: %v %v", reports, err)
	}
	seedRuntimeSentinel(t, env.Home)
	before := runtimeHomeManifest(t, env.Home)
	started := time.Now()
	id := fixture.start(t)
	reg, err := runtimeregistry.NewAt(layout.Workers())
	if err != nil {
		t.Fatal(err)
	}
	entry, err := reg.Read(id)
	if err != nil || entry.Mode != runtimeregistry.ModeHeadless || entry.LogPath != filepath.Join(layout.Workers(), id+".log") {
		t.Fatalf("same-run registry identity: %+v %v", entry, err)
	}
	e2eutil.WorkerConcurrencyWait(t, "real lease allocation or engine invocation missing", func() bool {
		return len(e2eutil.WorkerConcurrencyInvocations(t, fixture.barrier)) == 1
	})
	inv := e2eutil.WorkerConcurrencyInvocations(t, fixture.barrier)[0]
	fixture.requireChildren(t, inv)
	cwdBytes, err := os.ReadFile(filepath.Join(inv, "cwd"))
	if err != nil {
		t.Fatal(err)
	}
	cwd := strings.TrimSpace(string(cwdBytes))
	relative, err := filepath.Rel(layout.Workspaces(), cwd)
	if err != nil || !filepath.IsLocal(relative) || relative == "." {
		t.Fatalf("lease workspace outside override: %q %v", cwd, err)
	}
	var record executor.WorktreeRecord
	recordBytes, err := os.ReadFile(filepath.Join(filepath.Dir(cwd), "record.json")) // #nosec G703 -- cwd was checked beneath this fixture's private managed workspace base before reading its sibling record.
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(recordBytes, &record); err != nil {
		t.Fatal(err)
	}
	var row, owner, generation string
	if err := env.DB.QueryRow("SELECT id, leased_by, lease_generation FROM task_queue WHERE task_id=? AND status='leased'", task).Scan(&row, &owner, &generation); err != nil {
		t.Fatal(err)
	}
	if owner != id || record.TaskID != task || record.LeaseToken != row || record.LeaseGeneration != generation || record.RootDir != cwd {
		t.Fatalf("real lease record mismatch: %+v row=%s owner=%s generation=%s", record, row, owner, generation)
	}
	log, err := os.ReadFile(entry.LogPath)
	if err != nil || len(log) == 0 {
		t.Fatalf("same-run captured log missing/empty: %v", err)
	}
	source, err := executor.CanonicalWorktreePath(env.Root)
	if err != nil {
		t.Fatal(err)
	}
	reportPath := filepath.Join(layout.PruneReports(), fmt.Sprintf("%x.json", sha256.Sum256([]byte(source))))
	var report struct {
		Source    string    `json:"source"`
		ScannedAt time.Time `json:"scanned_at"`
		Complete  bool      `json:"complete"`
		Retained  []struct {
			Task *string `json:"task"`
			Root string  `json:"root_path"`
		} `json:"retained"`
	}
	data, err := os.ReadFile(reportPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &report); err != nil {
		t.Fatal(err)
	}
	if report.Source != source || !report.Complete || report.ScannedAt.Before(started) || len(report.Retained) != 1 || report.Retained[0].Root != inspection.RootDir || report.Retained[0].Task == nil || *report.Retained[0].Task != inspection.TaskID {
		t.Fatalf("fresh same-run prune report absent: %+v", report)
	}
	markers, err := filepath.Glob(filepath.Join(layout.BundledCache(), "weft-local", "*", ".weft-materialized.json"))
	if err != nil || len(markers) != 1 {
		t.Fatalf("cold bundled local cache not materialized: %v %v", markers, err)
	}
	marker, err := os.Lstat(markers[0])
	if err != nil || marker.ModTime().Before(started) {
		t.Fatalf("cache marker is not from this start: %v %v", marker, err)
	}
	assertRuntimeArtifactIdentity(t, entry.LogPath, filepath.Dir(markers[0]))
	fixture.assertReaders(t, id)
	fixture.stop(t, id)
	fixture.closePreparation(t)
	assertRuntimeManifestEqual(t, before, runtimeHomeManifest(t, env.Home))
}

func TestWorkerRuntimeOverridePoolSelection(t *testing.T) {
	fixture := newRuntimeDetachedFixture(t)
	project := fixture.env.CreateProject(t, "Pool selection")
	task := fixture.env.CreateTask(t, project, "Preserve a held lease across unset-env commands", "LOCAL_WORKER_SUCCESS")
	fixture.env.EnqueueTask(t, task, "codex")
	// Keep the backend off but leave scope selection to the tagged launcher.
	fixture.childEnv = e2eutil.WithoutEnv(fixture.childEnv, workerscope.ScopeEnv)
	id := fixture.start(t)
	e2eutil.WorkerConcurrencyWait(t, "pool selection real held lease missing", func() bool { return len(e2eutil.WorkerConcurrencyInvocations(t, fixture.barrier)) == 1 })
	fixture.requireChildren(t, e2eutil.WorkerConcurrencyInvocations(t, fixture.barrier)[0])
	held := fixture.runtimeLeaseIdentity(t, task)

	fixture.assertReaders(t, id)
	// Separate OS processes, with the runtime variable removed entirely. Keeping
	// an explicit private cache avoids irrelevant HOME cache writes in this arm.
	child := e2eutil.BuildTestEnv(fixture.env.Home, fixture.env.DBPath, "PATH="+fixture.env.PathEnv, "WEFT_BUNDLED_PLUGIN_CACHE="+strings.TrimSuffix(fixture.layout.BundledCache(), runtimepath.BundledCacheGenerationSuffix), "WEFT_RUNTIME_DIR=")
	unset := e2eutil.WithoutEnv(child, runtimepath.Env)
	selected, err := runtimepath.Resolve("", fixture.env.Home)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"worker", "list"}, {"worker", "logs", id}, {"worker", "stop", id}, {"worker", "stop", "--all"}} {
		stdout, stderr, err := fixture.run(t, unset, args...)
		output := stdout + stderr
		missing := args[1] == "logs" || args[1] == "stop" && len(args) == 3 && args[2] == id
		if missing && err == nil || !missing && err != nil {
			t.Fatalf("unset-env %v unexpected rc: %v\n%s", args, err, output)
		}
		if !strings.Contains(output, selected.Root) {
			t.Fatalf("unset-env %v did not name root %s: %s", args, selected.Root, output)
		}
		if after := fixture.runtimeLeaseIdentity(t, task); after != held || after.Owner != id || after.Status != "leased" {
			t.Fatalf("unset-env %v changed held lease: before=%+v after=%+v", args, held, after)
		}
		if fixture.recovery.Entry.VerifyLive() != runtimeregistry.VerdictMatch {
			t.Fatalf("unset-env %v changed worker identity", args)
		}
		if _, err := os.Lstat(selected.Workers()); !os.IsNotExist(err) {
			t.Fatalf("unset-env %v created default registry: %v", args, err)
		}
	}
	reg, err := runtimeregistry.NewAt(fixture.layout.Workers())
	if err != nil {
		t.Fatal(err)
	}
	entry, err := reg.Read(id)
	if err != nil || entry.VerifyLive() != runtimeregistry.VerdictMatch {
		t.Fatalf("unset-env stop touched override worker: %+v %v", entry, err)
	}
	fixture.stop(t, id)
}

func TestWorkerRuntimeOverrideRejectsChildAliases(t *testing.T) {
	for _, kind := range []string{"root-link", "root-group-writable", "root-world-writable", "workers", "cache", "workspaces", "worktree-prune-reports"} {
		t.Run(kind, func(t *testing.T) {
			fixture := newRuntimeDetachedFixture(t)
			root := fixture.layout.Root
			target := t.TempDir()
			switch kind {
			case "root-link":
				if err := os.Rename(root, root+"-saved"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(root+"-saved", root); err != nil {
					t.Fatal(err)
				}
			case "root-group-writable":
				if err := os.Chmod(root, 0770); err != nil {
					t.Fatal(err)
				}
			case "root-world-writable":
				if err := os.Chmod(root, 0702); err != nil {
					t.Fatal(err)
				}
			default:
				path := filepath.Join(root, kind)
				if err := os.RemoveAll(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, path); err != nil {
					t.Fatal(err)
				}
			}
			seedRuntimeSentinel(t, fixture.env.Home)
			before := runtimeHomeManifest(t, fixture.env.Home)
			_, stderr, err := fixture.run(t, fixture.childEnv, "worker", "start", "-d", "--silent", "--quiet")
			if err == nil {
				t.Fatalf("invalid %s admitted worker: %s", kind, stderr)
			}
			assertRuntimeManifestEqual(t, before, runtimeHomeManifest(t, fixture.env.Home))
			entries, err := os.ReadDir(target)
			if err != nil || len(entries) != 0 {
				t.Fatalf("alias target changed: %v %v", entries, err)
			}
			// Even an erroneous acknowledgement must not leave a detached worker alive.
			workers := fixture.layout.Workers()
			if kind == "root-link" {
				workers = filepath.Join(root+"-saved", "workers")
			}
			reg, err := runtimeregistry.NewAt(workers)
			if err != nil {
				t.Fatal(err)
			}
			members, err := reg.List()
			if err != nil {
				t.Fatal(err)
			}
			if len(members) != 0 {
				t.Fatalf("refused start left workers: %+v", members)
			}
		})
	}
}

type runtimeDetachedFixture struct {
	env             *e2eutil.LocalWorkerEnv
	layout          runtimepath.Layout
	childEnv        []string
	binary, barrier string
	recovery        e2eutil.DetachedWorkerRecovery
	tree            *e2eutil.OwnedProcessTree
	stopped         bool
}

func newRuntimeDetachedFixture(t *testing.T) *runtimeDetachedFixture {
	t.Helper()
	for _, name := range []string{"git", "sh", "ps"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Fatalf("required supported-platform prerequisite %s: %v", name, err)
		}
	}
	binary := e2eutil.ResolveCapstoneBinary(t).Binary
	if !filepath.IsAbs(binary) {
		t.Fatalf("required binary is not absolute: %q", binary)
	}
	if info, err := os.Stat(binary); err != nil || info.Mode().Perm()&0111 == 0 { // #nosec G703 -- absolute supervisor-selected test binary, or the harness-built binary; no untrusted request supplies this path.
		t.Fatalf("required executable binary unavailable: %v", err)
	}
	root := filepath.Join(t.TempDir(), "pool")
	cfg := "max_concurrent: 1\nexecutors:\n  - name: codex\n    adapter: codex\n    max_concurrent: 1\nworker:\n  poll_interval: 50ms\n  backoff_max: 100ms\n"
	env := e2eutil.NewLocalWorkerEnvWithDaemonConfig(t, 0, cfg, "WEFT_RUNTIME_DIR="+root, "WEFT_BUNDLED_PLUGIN_CACHE=", "WEFT_WORKER_CREDENTIAL=")
	env.WriteSingleStageWorkflow(t)
	// Managed provisioning needs real committed HEAD; arbitrary executor writes
	// are restricted to this fixture's barrier and allocated worktree.
	for _, args := range [][]string{{"init", "-q", env.Root}, {"-C", env.Root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "initial"}} {
		cmd := exec.Command("git", args...)
		cmd.Env = e2eutil.BuildTestEnv(env.Home, env.DBPath)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("required git source: %v %s", err, out)
		}
	}
	// The preparation MCP keeps its original HOME; worker bootstrap gets a fresh HOME.
	env.Home = t.TempDir()
	layout := e2eutil.WorkerRuntime(t, env.Home, e2eutil.BuildTestEnv(env.Home, env.DBPath, "WEFT_RUNTIME_DIR="+root))
	physicalSource, err := filepath.EvalSymlinks(env.Root)
	if err != nil {
		t.Fatal(err)
	}
	physicalHome, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(filepath.Join(physicalHome, ".weft"), physicalSource)
	if err != nil || filepath.IsLocal(rel) {
		t.Fatal("fixture source lies under sentinel HOME/.weft")
	}
	physicalDB, err := filepath.EvalSymlinks(env.DBPath)
	if err != nil {
		t.Fatal(err)
	}
	dbRel, err := filepath.Rel(physicalSource, physicalDB)
	if err != nil || !filepath.IsLocal(dbRel) {
		t.Fatal("fixture project DB escaped source")
	}
	assertRuntimeGitCommonOutsideHome(t, env)
	barrier := filepath.Join(env.Root, "barriers")
	if err := os.Mkdir(barrier, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(env.Root, "bin", "codex"), []byte(e2eutil.WorkerConcurrencyEngineScript), 0700); err != nil {
		t.Fatal(err)
	}
	child := e2eutil.BuildTestEnv(env.Home, env.DBPath, "PATH="+env.PathEnv, "WEFT_RUNTIME_DIR="+root, "WEFT_BUNDLED_PLUGIN_CACHE=", "WEFT_WORKER_CREDENTIAL=", "WEFT_LOG_LEVEL=INFO", "E2E_ENGINE_BARRIER="+barrier, "E2E_ENGINE_EXEC_LOG="+env.ExecLog)
	return &runtimeDetachedFixture{env: env, layout: layout, childEnv: child, binary: binary, barrier: barrier, recovery: e2eutil.DetachedWorkerRecovery{WorkersDir: layout.Workers()}}
}

func (f *runtimeDetachedFixture) run(t *testing.T, env []string, args ...string) (string, string, error) {
	t.Helper()
	return f.runContext(t.Context(), env, args...)
}

func (f *runtimeDetachedFixture) runContext(ctx context.Context, env []string, args ...string) (string, string, error) {
	cmd := exec.CommandContext(ctx, f.binary, args...)
	cmd.Dir = f.env.Root
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	return stdout.String(), stderr.String(), err
}

func (f *runtimeDetachedFixture) start(t *testing.T) string {
	t.Helper()
	// The launch helper installs this teardown before launch and invokes it
	// before its identity-verified forced-cleanup fallback.
	graceful := func(tree *e2eutil.OwnedProcessTree) error {
		f.tree = tree
		if f.stopped {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if f.tree != nil {
			if err := f.tree.CleanupThrough(ctx, func() error {
				recoveryErr := f.recovery.Recover(f.tree)
				releaseErr := os.WriteFile(filepath.Join(f.barrier, "release-all"), nil, 0600)
				var stopErr error
				if f.recovery.Entry.WorkerID != "" {
					_, _, stopErr = f.runContext(ctx, f.childEnv, "worker", "stop", f.recovery.Entry.WorkerID)
				}
				return errors.Join(recoveryErr, releaseErr, stopErr)
			}); err != nil {
				t.Errorf("detached graceful cleanup: %v", err)
				return err
			}
		}
		return nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	// Registered before RunObservedCommand so its recovery/teardown runs first.
	t.Cleanup(cancel)
	command := exec.CommandContext(ctx, f.binary, "worker", "start", "-d", "--silent", "--quiet")
	command.Env = f.childEnv
	command.Dir = f.env.Root
	var stdout, stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	var err error
	f.tree, err = e2eutil.RunObservedCommand(t, ctx, command, graceful, f.recovery.Recover)
	if err != nil {
		t.Fatalf("real detached start failed: %v\n%s\n%s", err, stdout.String(), stderr.String())
	}
	reg, err := runtimeregistry.NewAt(f.layout.Workers())
	if err != nil {
		t.Fatal(err)
	}
	entries, err := reg.List()
	if err != nil || len(entries) != 1 {
		t.Fatalf("detached acknowledgement missing: %v %v", entries, err)
	}
	f.recovery.Entry = entries[0]
	id := f.recovery.Entry.WorkerID
	if err := f.tree.RetainDetachedEntry(f.recovery.Entry); err != nil {
		t.Fatal(err)
	}
	f.recovery.Retained = true

	inheritedScope := false
	for _, entry := range f.childEnv {
		if strings.HasPrefix(entry, workerscope.ScopeEnv+"=") {
			inheritedScope = true
			break
		}
	}
	if err := checkDetachedWorkerID(strings.TrimSpace(stdout.String()), id, os.Getenv(workerscope.ScopeEnv), inheritedScope); err != nil {
		t.Fatal(err)
	}
	return id
}

func checkDetachedWorkerID(reported, registered, packageScope string, inherited bool) error {
	if reported != registered {
		return fmt.Errorf("detached launcher reported %q, registry has %q", reported, registered)
	}
	if !workerscope.ValidScope(packageScope) {
		return fmt.Errorf("invalid TestMain worker scope %q", packageScope)
	}
	id, ok := strings.CutPrefix(registered, "worker-test-")
	scope, suffix, found := strings.Cut(id, "-")
	_, suffixErr := hex.DecodeString(suffix)
	if !ok || !found || !workerscope.ValidScope(scope) || len(suffix) != 8 || suffixErr != nil || strings.ToLower(suffix) != suffix {
		return fmt.Errorf("detached worker ID %q is outside the test format", registered)
	}
	if (scope == packageScope) != inherited {
		return fmt.Errorf("detached worker scope = %q, package scope = %q, inheritance = %t", scope, packageScope, inherited)
	}
	return nil
}
func (f *runtimeDetachedFixture) assertReaders(t *testing.T, id string) {
	t.Helper()
	for _, args := range [][]string{{"worker", "list"}, {"worker", "logs", id}} {
		stdout, stderr, err := f.run(t, f.childEnv, args...)
		if err != nil || stdout == "" {
			t.Fatalf("same-pool reader %v: %v %s %s", args, err, stdout, stderr)
		}
		if args[1] == "list" && !strings.Contains(stdout, id) {
			t.Fatalf("same-pool list missing %s: %s", id, stdout)
		}
	}
}
func (f *runtimeDetachedFixture) stop(t *testing.T, id string) {
	t.Helper()
	if f.recovery.Entry.WorkerID != id || f.tree == nil {
		t.Fatal("worker identity/tree missing before stop")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := f.tree.ObserveThrough(ctx, func() error {
		if err := os.WriteFile(filepath.Join(f.barrier, "release-all"), nil, 0600); err != nil {
			return err
		}
		stdout, stderr, err := f.runContext(ctx, f.childEnv, "worker", "stop", id)
		if err != nil || !strings.Contains(stdout, id) {
			return fmt.Errorf("same-pool stop: %v %s %s", err, stdout, stderr)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// Registry removal is independent evidence, never the exit barrier.
	reg, err := runtimeregistry.NewAt(f.layout.Workers())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Read(id); !os.IsNotExist(err) {
		t.Fatalf("stopped worker registry entry remains: %v", err)
	}
	f.stopped = true
}

func (f *runtimeDetachedFixture) closePreparation(t *testing.T) {
	t.Helper()
	tree := e2eutil.ObserveOwnedProcessTree(t, f.env.MCP.Cmd.Process.Pid, false)
	if err := tree.RequireChildren(f.pluginExecutable(t), 0); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := tree.ObserveThrough(ctx, func() error { return f.env.MCP.CloseAndReap(10 * time.Second) }); err != nil {
		t.Fatalf("close/reap preparation tree: %v", err)
	}
	if f.env.MCP.Cmd.ProcessState == nil || !f.env.MCP.Cmd.ProcessState.Exited() {
		t.Fatal("preparation MCP was not reaped")
	}
}

// Seed retention through managed-workspace APIs, without injecting queue state
// or prewriting a report. A clean registration intentionally has no report.
// This creates a new v3 record with an opaque fixture run label; it does not
// recover a legacy record or execute a synthetic run.
func seedRuntimeInspectionWorktree(t *testing.T, f *runtimeDetachedFixture) *executor.Workspace {
	t.Helper()
	ref := executor.LeaseRef{Token: "runtime-inspection-fixture", Generation: "1"}
	provisioner, err := executor.NewManagedWorktreeProvisioner(executor.ManagedWorktreeConfig{
		BaseDir: f.layout.Workspaces(), SourceRoot: f.env.Root,
		Lease: &executor.ManagedWorktreeLease{Ref: ref, HeartbeatInterval: time.Second, ServerTime: time.Now().UTC().Add(-time.Hour)},
	})
	if err != nil {
		t.Fatal(err)
	}
	workspace, err := provisioner.Provision(t.Context(), executor.ProvisionOpts{RunID: "runtime-inspection-run", TaskID: "runtime-inspection-fixture", Lease: ref})
	if err != nil {
		t.Fatal(err)
	}
	// This removal is registered before worker cleanup. LIFO runs worker
	// teardown first, then removes the inspection worktree.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		command := exec.CommandContext(ctx, "git", "-C", f.env.Root, "worktree", "remove", "--force", "--", workspace.RootDir)
		command.Env = f.childEnv
		if output, err := command.CombinedOutput(); err != nil {
			t.Errorf("inspection fixture cleanup: %v %s", err, output)
		}
	})
	recorder, ok := provisioner.(executor.WorkspaceDispositionRecorder)
	if !ok {
		t.Fatal("managed provisioner cannot record inspection retention")
	}
	if err := recorder.RecordWorkspaceDisposition(t.Context(), workspace, executor.WorktreeInspectionOnly); err != nil {
		t.Fatal(err)
	}
	return workspace
}

func (f *runtimeDetachedFixture) assertSeparatePreparationHome(t *testing.T) {
	t.Helper()
	var preparationHome string
	for _, pair := range f.env.MCP.Cmd.Env {
		if strings.HasPrefix(pair, "HOME=") {
			preparationHome = strings.TrimPrefix(pair, "HOME=")
		}
	}
	if preparationHome == "" || preparationHome == f.env.Home {
		t.Fatal("preparation and worker must use different HOME directories")
	}
}

func assertRuntimeArtifactIdentity(t *testing.T, logPath, cacheVersion string) {
	t.Helper()
	for _, path := range []string{logPath + logsink.CaptureReceiptSuffix, logPath + logsink.GenerationSuffix} {
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			t.Fatalf("same-run capture artifact missing or unsafe: %s: %v %v", path, info, err)
		}
	}
	// Crash bytes go through the collector's pipe; its sanitized file is created
	// lazily on crash output, so a clean start must not create a raw crash file.
	if crash, err := os.Lstat(logsink.CrashPath(logPath)); !os.IsNotExist(err) {
		t.Fatalf("clean start crash file must be absent: %v %v", crash, err)
	}
	staged := filepath.Join(e2eutil.FindRepoRoot(), "internal", "plugin", "bundled", "staged", "weft-local", "bin", "weft-local")
	expected, err := os.ReadFile(staged)
	if err != nil || len(expected) == 0 {
		t.Fatalf("required staged binary unavailable: %v", err)
	}
	actual, err := os.ReadFile(filepath.Join(cacheVersion, "bin", "weft-local"))
	if err != nil || len(actual) == 0 {
		t.Fatalf("cold cache binary unavailable: %v", err)
	}
	if sha256.Sum256(actual) != sha256.Sum256(expected) {
		t.Fatal("cold cached weft-local binary differs from the staged build")
	}
	t.Logf("cold bundled child sha256=%x", sha256.Sum256(actual))
}

type runtimeHeldLease struct{ Token, Owner, Generation, Status string }

func (f *runtimeDetachedFixture) runtimeLeaseIdentity(t *testing.T, task string) runtimeHeldLease {
	t.Helper()
	var lease runtimeHeldLease
	if err := f.env.DB.QueryRow("SELECT id, leased_by, lease_generation, status FROM task_queue WHERE task_id=?", task).Scan(&lease.Token, &lease.Owner, &lease.Generation, &lease.Status); err != nil {
		t.Fatal(err)
	}
	if lease.Token == "" || lease.Generation == "" || lease.Status != "leased" {
		t.Fatalf("real lease not held: %+v", lease)
	}
	return lease
}

func assertRuntimeGitCommonOutsideHome(t *testing.T, env *e2eutil.LocalWorkerEnv) {
	t.Helper()
	common, err := executor.WorktreeCommonDirectory(t.Context(), env.Root)
	if err != nil {
		t.Fatalf("required canonical Git common dir: %v", err)
	}
	home, err := filepath.EvalSymlinks(env.Home)
	if err != nil {
		t.Fatal(err)
	}
	physical, err := executor.CanonicalWorktreePath(common)
	if err != nil {
		t.Fatal(err)
	}
	rel, err := filepath.Rel(filepath.Join(home, ".weft"), filepath.FromSlash(physical))
	if err != nil || filepath.IsLocal(rel) {
		t.Fatal("fixture Git common directory lies under sentinel HOME/.weft")
	}
}

func (f *runtimeDetachedFixture) pluginExecutable(t *testing.T) string {
	t.Helper()
	binaries, err := filepath.Glob(filepath.Join(f.layout.BundledCache(), "weft-local", "*", "bin", "weft-local"))
	if err != nil || len(binaries) != 1 {
		t.Fatalf("known bundled plugin executable missing: %v %v", binaries, err)
	}
	physical, err := filepath.EvalSymlinks(binaries[0])
	if err != nil {
		t.Fatal(err)
	}
	return physical
}
func (f *runtimeDetachedFixture) requireChildren(t *testing.T, invocation string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(invocation, "pid")) // #nosec G703 -- invocation comes from this fixture's private barrier directory, created by its controlled executor.
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		t.Fatalf("acknowledged executor PID missing: %q %v", raw, err)
	}
	f.tree.Refresh(t)
	if err := f.tree.RequireChildren(f.pluginExecutable(t), pid); err != nil {
		t.Fatal(err)
	}
}
