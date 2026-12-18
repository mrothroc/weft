package pluginserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/executor"
	coreworker "wefthq.dev/weft/core/worker"
	"wefthq.dev/weft/internal/daemon/daemonproto"
)

func capturePruneLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}
func registerPruneFixture(t *testing.T, f *workspacePruneFixture) error {
	t.Helper()
	return registerPruneBackend(t, newPruneFixtureBackend(t, f), f)
}
func newPruneFixtureBackend(t *testing.T, f *workspacePruneFixture) *daemonWorkerBackend {
	t.Helper()
	f.composeRuntimeInputs()
	b, err := newTestDaemonWorkerBackend(f.plugin)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func registerPruneBackend(t *testing.T, b *daemonWorkerBackend, f *workspacePruneFixture) error {
	t.Helper()
	raw, err := json.Marshal(daemonproto.WorkerRegisterParams{Identity: coreworker.WorkerIdentity{Engines: []string{"codex", "engine"}, WorkerID: "pruner", Labels: map[string]string{coreworker.ProjectRootLabel: f.source}}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = b.handleRegister(context.Background(), raw)
	return err
}
func requirePruneSummary(t *testing.T, logs *bytes.Buffer, incomplete bool) map[string]any {
	t.Helper()
	count := 0
	var summary map[string]any
	for _, line := range strings.Split(logs.String(), "\n") {
		var row map[string]any
		if json.Unmarshal([]byte(line), &row) == nil && row["msg"] == "worker startup worktree prune complete" {
			count++
			summary = row
		}
	}
	if count != 1 || summary["level"] != "INFO" || summary["incomplete"] != incomplete {
		t.Fatalf("summary count=%d row=%v logs=%s", count, summary, logs.String())
	}
	for _, key := range []string{"project_root", "scanned", "deleted", "retained", "deferred", "errors", "duration"} {
		if _, ok := summary[key]; !ok {
			t.Fatalf("summary lacks %s: %v", key, summary)
		}
	}
	return summary
}
func installPruneGitFault(t *testing.T, mode, report string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip(err)
	}
	bin := t.TempDir()
	script := `#!/bin/sh
if [ "$3" = worktree ] && [ "$4" = remove ]; then
 if [ "$WEFT_TEST_PRUNE_MODE" = wait ]; then
  printf 'ready\n' > "$WEFT_TEST_PRUNE_READY"
  IFS= read -r release < "$WEFT_TEST_PRUNE_RELEASE"
  exit 1
 fi
 if [ "$WEFT_TEST_PRUNE_MODE" = report ]; then mkdir -p "$WEFT_TEST_PRUNE_REPORT"; touch "$WEFT_TEST_PRUNE_REPORT/block"; fi
fi
exec "$WEFT_TEST_PRUNE_REAL_GIT" "$@"
`
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WEFT_TEST_PRUNE_MODE", mode)
	t.Setenv("WEFT_TEST_PRUNE_REPORT", report)
	t.Setenv("WEFT_TEST_PRUNE_REAL_GIT", real)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}
func TestWorktreePruneStartupSummarySuccess(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	ws := f.acquire(t, executor.LeaseRef{Token: "orphan", Generation: "1"}, "allocating", executor.WorktreeUnpublished)
	logs := capturePruneLogs(t)
	if err := registerPruneFixture(t, f); err != nil {
		t.Fatal(err)
	}
	requirePruneRoot(t, ws, false)
	row := requirePruneSummary(t, logs, false)
	if row["deleted"] != float64(1) || row["errors"] != float64(0) {
		t.Fatal(row)
	}
}
func TestWorktreePruneGitFailureDoesNotBlockOthers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	bad := f.acquire(t, executor.LeaseRef{Token: "locked", Generation: "1"}, "allocating", executor.WorktreeUnpublished)
	good := f.acquire(t, executor.LeaseRef{Token: "good", Generation: "1"}, "allocating", executor.WorktreeUnpublished)
	pruneGit(t, f.source, "worktree", "lock", bad.RootDir)
	logs := capturePruneLogs(t)
	if err := registerPruneFixture(t, f); err != nil {
		t.Fatalf("prune blocked registration: %v", err)
	}
	requirePruneRoot(t, bad, true)
	requirePruneRoot(t, good, false)
	requirePruneSummary(t, logs, true)
	data, err := os.ReadFile(f.reportPath())
	if err != nil || !strings.Contains(string(data), "prune incomplete:") || !strings.Contains(string(data), "deferred to next start") {
		t.Fatalf("partial report=%s,%v", data, err)
	}
	// A subsequent startup retries the exact retained registration.
	pruneGit(t, f.source, "worktree", "unlock", bad.RootDir)
	logs.Reset()
	if err := registerPruneFixture(t, f); err != nil {
		t.Fatalf("retry blocked registration: %v", err)
	}
	requirePruneRoot(t, bad, false)
	requirePruneSummary(t, logs, false)
	if _, err := os.Stat(f.reportPath()); !os.IsNotExist(err) {
		t.Fatalf("successful retry left incomplete report: %v", err)
	}
}
func TestWorktreePruneReportFailureAllowsRegistration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	f.acquire(t, executor.LeaseRef{Token: "orphan", Generation: "1"}, "allocating", executor.WorktreeUnpublished)
	installPruneGitFault(t, "report", f.reportPath())
	logs := capturePruneLogs(t)
	if err := registerPruneFixture(t, f); err != nil {
		t.Fatalf("report write ended registration: %v", err)
	}
	requirePruneSummary(t, logs, true)
	if !strings.Contains(logs.String(), "prune incomplete:") {
		t.Fatalf("failure not marked: %s", logs.String())
	}
}
func TestWorktreePruneStartupBudgetSummary(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	var roots []*executor.Workspace
	for _, token := range []string{"one", "two", "three", "four"} {
		roots = append(roots, f.acquire(t, executor.LeaseRef{Token: token, Generation: "1"}, "allocating", executor.WorktreeUnpublished))
	}
	installPruneGitFault(t, "wait", "")
	dir := t.TempDir()
	readyPath, releasePath := filepath.Join(dir, "ready"), filepath.Join(dir, "release")
	if out, err := exec.Command("mkfifo", readyPath, releasePath).CombinedOutput(); err != nil {
		t.Fatalf("make prune rendezvous: %v: %s", err, out)
	}
	t.Setenv("WEFT_TEST_PRUNE_READY", readyPath)
	t.Setenv("WEFT_TEST_PRUNE_RELEASE", releasePath)
	ready := openPruneFIFO(t, readyPath)
	release := openPruneFIFO(t, releasePath)
	seen := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(ready).ReadString('\n')
		seen <- line
	}()
	b := newPruneFixtureBackend(t, f)
	armed := make(chan *fixtureDeadline, 1)
	b.pruneTimeout = func(ctx context.Context, duration time.Duration) (context.Context, context.CancelFunc) {
		if duration != 10*time.Second {
			t.Errorf("prune requested %s, want 10s", duration)
		}
		deadline := newFixtureDeadline(ctx, duration)
		armed <- deadline
		return deadline, deadline.stop
	}
	logs := capturePruneLogs(t)
	start := time.Now()
	result := make(chan error, 1)
	go func() { result <- registerPruneBackend(t, b, f) }()
	joined := false
	defer func() {
		if !joined {
			_, _ = release.WriteString("release\n")
			<-result
		}
	}()
	ceiling := time.NewTimer(12 * time.Second)
	defer ceiling.Stop()
	var deadline *fixtureDeadline
	select {
	case deadline = <-armed:
		t.Logf("prune arm elapsed=%s deadline=%s", time.Since(start), deadline.cutoff)
	case <-ceiling.C:
		t.Fatal("registration did not arm the 10s prune budget")
	}
	select {
	case line := <-seen:
		if line != "ready\n" {
			t.Fatalf("wrong Git remove readiness: %q", line)
		}
		t.Logf("Git remove entered elapsed=%s", time.Since(start))
	case err := <-result:
		joined = true
		t.Fatalf("registration finished before the Git remove rendezvous: %v", err)
	case <-ceiling.C:
		t.Fatal("Git remove never entered its rendezvous")
	}
	deadline.expire()
	t.Logf("prune deadline fired elapsed=%s", time.Since(start))
	select {
	case err := <-result:
		joined = true
		if err != nil {
			t.Errorf("budget ended registration: %v", err)
		}
	case <-ceiling.C:
		t.Fatal("registration did not join Git before fallback release")
	}
	if err := deadline.Err(); err != context.DeadlineExceeded {
		t.Errorf("prune missed controlled expiry: %v", err)
	}
	t.Logf("prune and Git joined elapsed=%s", time.Since(start))
	if elapsed := time.Since(start); elapsed > 12*time.Second {
		t.Errorf("prune exceeded named 10s budget: %s", elapsed)
	}
	for _, ws := range roots {
		requirePruneRoot(t, ws, true)
	}
	row := requirePruneSummary(t, logs, true)
	if row["deferred"] != float64(len(roots)) {
		t.Fatalf("leftovers not deferred: %v", row)
	}
}

func openPruneFIFO(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestWorktreePruneStaleRecordIsActiveUnknown(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	f := newWorkspacePruneFixture(t)
	ws := f.acquire(t, executor.LeaseRef{Token: "stale", Generation: "1"}, "ready", executor.WorktreeCleanupReady)
	if err := os.WriteFile(filepath.Join(filepath.Dir(ws.RootDir), "activity-stale.json"), []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := registerPruneFixture(t, f); err != nil {
		t.Fatal(err)
	}
	requirePruneRoot(t, ws, true)
	data, err := os.ReadFile(f.reportPath())
	if err != nil || !strings.Contains(string(data), "active-unknown") {
		t.Fatalf("stale report=%s,%v", data, err)
	}
}

func TestWorktreePruneRuntimeInsideRepositoryRefused(t *testing.T) {
	for _, name := range []string{"checkout", "common-dir-only"} {
		t.Run(name, func(t *testing.T) {
			f := newWorkspacePruneFixture(t)
			common, err := executor.WorktreeCommonDirectory(t.Context(), f.source)
			if err != nil {
				t.Fatal(err)
			}
			home := f.source
			if name == "common-dir-only" {
				linked := filepath.Join(t.TempDir(), "linked")
				pruneGit(t, f.source, "worktree", "add", "--detach", linked, "HEAD")
				t.Cleanup(func() { pruneGit(t, f.source, "worktree", "remove", "--force", linked) })
				f.source = linked
				home = common
			}
			runtimeRoot := runtimeLayoutForTest(t, home).Root
			logs := capturePruneLogs(t)
			err = pruneWorkerWorkspaces(t.Context(), f.store, f.source, runtimeRoot, time.Now().UTC())
			if err == nil || !strings.HasPrefix(err.Error(), "worktree prune runtime directory must be outside repository:") {
				t.Fatalf("runtime inside repository must be refused with shared diagnostic: %v", err)
			}
			for _, path := range []string{f.source, common, runtimeRoot} {
				canonical, canonicalErr := executor.CanonicalWorktreePath(path)
				if canonicalErr != nil {
					t.Fatal(canonicalErr)
				}
				if !strings.Contains(err.Error(), filepath.FromSlash(canonical)) {
					t.Fatalf("shared diagnostic lacks path %q: %v", canonical, err)
				}
			}
			requirePruneSummary(t, logs, true)
			before := pruneGit(t, f.source, "status", "--porcelain")
			logs.Reset()
			t.Setenv("HOME", home)
			if err := registerPruneFixture(t, f); err != nil {
				t.Fatalf("prune refusal blocked registration: %v", err)
			}
			requirePruneSummary(t, logs, true)
			if !strings.Contains(logs.String(), "worktree prune runtime directory must be outside repository") {
				t.Fatalf("prune refusal was not visible: %s", logs.String())
			}
			if after := pruneGit(t, f.source, "status", "--porcelain"); after != before {
				t.Fatalf("refusal changed source status: before=%q after=%q", before, after)
			}
		})
	}
}
