package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"testing"
	"time"

	gomcp "github.com/mark3labs/mcp-go/mcp"
	"wefthq.dev/weft/internal/freshness"
)

// Supply the running revision separately from the current source checkout.
func provenanceFixtureWatcher(path, root, revision string) *staleBinaryWatcher {
	d := fixtureDeps(path)
	d.sourceLocation = func() string { return filepath.Join(root, "internal", "mcp", "stale_binary_provenance.go") }
	d.git = runStalenessGit
	d.buildInfo = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: revision}, {Key: "vcs.modified", Value: "false"}}}, true
	}
	return newStaleBinaryWatcherWithDeps(d)
}

func fixtureGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	cmd.Env = append(fixtureGitEnv(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+filepath.Join(root, "no-config"), "GIT_AUTHOR_NAME=Fixture", "GIT_AUTHOR_EMAIL=fixture@example.invalid", "GIT_COMMITTER_NAME=Fixture", "GIT_COMMITTER_EMAIL=fixture@example.invalid")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestStaleBinaryWatcher_SymlinkSourceRoot(t *testing.T) {
	enableStalenessGuard(t)
	physical := t.TempDir()
	root := filepath.Join(t.TempDir(), "linked-source")
	if err := os.Symlink(physical, root); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "init", "-q")
	fixtureGit(t, root, "-c", "core.hooksPath=/dev/null", "commit", "--allow-empty", "-qm", "A")
	revision := fixtureGit(t, root, "rev-parse", "HEAD")
	w := provenanceFixtureWatcher(writeFakeBinary(t, "weft"), root, revision)
	calls := 0
	tool := staticTextTool{name: "plain"}
	handler := wrapToolHandlerWithStaleBinaryHardFail(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		calls++
		return gomcp.NewToolResultText("ok"), nil
	}, w)
	result, err := handler(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatal(err)
	}
	s := w.status()
	t.Logf("build=%s source=%s verdict=%s reason=%s inner_calls=%d", s.buildRevision, s.sourceRevision, s.freshness, s.reason, calls)
	if s.freshness != "current" || result.IsError || calls != 1 {
		t.Fatalf("symlink source root: want current and handler runs; got %s/%s inner_calls=%d", s.freshness, s.reason, calls)
	}
}

func TestStaleBinaryWatcher_AlreadyStaleAtBoot(t *testing.T) {
	enableStalenessGuard(t)
	root := t.TempDir()
	fixtureGit(t, root, "init", "-q")
	fixtureGit(t, root, "-c", "core.hooksPath=/dev/null", "commit", "--allow-empty", "-qm", "A")
	revision := fixtureGit(t, root, "rev-parse", "HEAD")
	fixtureGit(t, root, "-c", "core.hooksPath=/dev/null", "commit", "--allow-empty", "-qm", "B")
	head := fixtureGit(t, root, "rev-parse", "HEAD")
	path := writeFakeBinary(t, "weft")
	past := time.Now().Add(-18 * 24 * time.Hour)
	if err := os.Chtimes(path, past, past); err != nil {
		t.Fatal(err)
	}
	w := provenanceFixtureWatcher(path, root, revision)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	delta := info.ModTime().Sub(w.startTime)
	if delta >= 0 {
		t.Fatalf("fixture delta must be strictly negative: %s", delta)
	}
	calls := 0
	tool := staticTextTool{name: "plain"}
	handler := wrapToolHandlerWithStaleBinaryHardFail(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		calls++
		return gomcp.NewToolResultText("ok"), nil
	}, w)
	result, err := handler(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("delta=%s build=%s source=%s refuses=%t inner_calls=%d", delta, revision, head, w.isStale(), calls)
	if !w.isStale() {
		t.Fatal("already-stale-at-boot: negative delta must still refuse with stale/source_revision_mismatch")
	}
	assertGuardRefusal(t, w, "stale", "source_revision_mismatch")
	if !result.IsError || calls != 0 {
		t.Fatalf("expected refusal before handler: result=%+v inner_calls=%d", result, calls)
	}
}

func TestStaleBinaryWatcher_RebuiltAfterBoot(t *testing.T) {
	enableStalenessGuard(t)
	path := writeFakeBinary(t, "weft")
	deps := fixtureDeps(path)
	w := newStaleBinaryWatcherWithDeps(deps)
	future := w.startTime.Add(3 * time.Second)
	if future.Sub(w.startTime) <= stalenessTimeTolerance {
		t.Fatal("arm b delta must exceed tolerance")
	}
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	w.mu.Lock()
	w.lastCheck = time.Time{}
	w.mu.Unlock()
	assertGuardRefusal(t, w, "stale", "binary_rebuilt_after_start")
}

func fixtureDeps(path string) stalenessDeps {
	d := productionStalenessDeps()
	d.executable = func() (string, error) { return path, nil }
	d.buildInfo = func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs", Value: "git"}, {Key: "vcs.revision", Value: strings.Repeat("a", 40)}, {Key: "vcs.modified", Value: "false"}}}, true
	}
	d.sourceLocation = func() string {
		return filepath.Join(filepath.Dir(path), "internal", "mcp", "stale_binary_provenance.go")
	}
	d.releaseStamp = ""
	d.revisionStamp, d.modifiedStamp, d.linkedStamp = "", "", ""
	d.git = func(context.Context, string) (string, error) {
		return strings.Repeat("a", 40) + "\n" + filepath.Dir(path) + "\n", nil
	}
	return d
}

func assertGuardRefusal(t *testing.T, w *staleBinaryWatcher, freshness, reason string) {
	t.Helper()
	assertStalenessGuardEnabled(t)
	calls := 0
	tool := staticTextTool{name: "plain"}
	h := wrapToolHandlerWithStaleBinaryHardFail(tool, func(context.Context, gomcp.CallToolRequest) (*gomcp.CallToolResult, error) {
		calls++
		return gomcp.NewToolResultText("ok"), nil
	}, w)
	result, err := h(context.Background(), gomcp.CallToolRequest{})
	if err != nil {
		t.Fatal(err)
	}
	s := w.status()
	t.Logf("delta=%s build=%s source=%s verdict=%s reason=%s inner_calls=%d", s.diskMod.Sub(s.startTime), s.buildRevision, s.sourceRevision, s.freshness, s.reason, calls)
	if s.freshness != freshness || s.reason != reason || !result.IsError || calls != 0 {
		t.Fatalf("want %s/%s and zero inner calls; got %+v calls=%d", freshness, reason, s, calls)
	}
	f := assertFreshness(t, result, freshness)
	if f["reason"] != reason || f["binary_modtime"] != freshnessTimestamp(s.diskMod) || f["daemon_started"] != freshnessTimestamp(s.startTime) {
		t.Fatalf("nested refusal evidence: %v", f)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["error"] != "daemon_stale" || !strings.HasPrefix(payload["message"].(string), "weft daemon is stale:") || !strings.Contains(payload["message"].(string), "Fully exit and relaunch your MCP client") || !strings.Contains(payload["recovery_action"].(string), "/mcp reconnect") {
		t.Fatalf("broken error contract: %v", payload)
	}
}

func TestStaleBinaryWatcher_ProvenancePolicy(t *testing.T) {
	cases := []struct {
		name, verdict, reason string
		change                func(*stalenessDeps)
	}{
		{"matching", "current", "", func(*stalenessDeps) {}},
		{"CRLF output", "current", "", func(d *stalenessDeps) {
			git := d.git
			d.git = func(ctx context.Context, root string) (string, error) {
				out, err := git(ctx, root)
				return strings.ReplaceAll(out, "\n", "\r\n"), err
			}
		}},
		{"same missing root", "unverifiable", "source_repository_invalid", func(d *stalenessDeps) {
			root := filepath.Join(t.TempDir(), "missing")
			d.sourceLocation = func() string { return filepath.Join(root, "internal", "mcp", "stale_binary_provenance.go") }
			d.git = func(context.Context, string) (string, error) {
				return strings.Repeat("a", 40) + "\n" + root + "\n", nil
			}
		}},
		{"no build info", "unverifiable", "build_provenance_missing", func(d *stalenessDeps) { d.buildInfo = func() (*debug.BuildInfo, bool) { return nil, false } }},
		{"no vcs", "unverifiable", "build_provenance_missing", func(d *stalenessDeps) {
			d.buildInfo = func() (*debug.BuildInfo, bool) { return &debug.BuildInfo{}, true }
		}},
		{"dirty build", "unverifiable", "dirty_build", func(d *stalenessDeps) {
			f := d.buildInfo
			d.buildInfo = func() (*debug.BuildInfo, bool) { b, ok := f(); b.Settings[2].Value = "true"; return b, ok }
		}},
		{"release", "current", "", func(d *stalenessDeps) {
			d.releaseStamp = "release"
			d.sourceLocation = func() string { return "trimmed/path.go" }
			d.git = func(context.Context, string) (string, error) { t.Fatal("distribution ran git"); return "", nil }
		}},
		{"proxy version", "current", "", func(d *stalenessDeps) {
			d.buildInfo = func() (*debug.BuildInfo, bool) {
				return &debug.BuildInfo{Main: debug.Module{Version: "v1.2.3", Sum: "h1:fixture"}}, true
			}
			d.git = func(context.Context, string) (string, error) { t.Fatal("proxy ran git"); return "", nil }
		}},
		{"trimpath is not release", "unverifiable", "source_root_unknown", func(d *stalenessDeps) {
			d.sourceLocation = func() string { return "wefthq.dev/weft/internal/mcp/stale_binary_provenance.go" }
		}},
		{"source missing", "unverifiable", "source_missing", func(d *stalenessDeps) {
			d.sourceLocation = func() string { return "/nonexistent-weft-fixture/internal/mcp/stale_binary_provenance.go" }
			d.git = func(context.Context, string) (string, error) { return "", os.ErrNotExist }
		}},
		{"wrong root", "unverifiable", "source_repository_invalid", func(d *stalenessDeps) {
			d.git = func(context.Context, string) (string, error) {
				return strings.Repeat("a", 40) + "\n/another/root\n", nil
			}
		}},
		{"git failure", "unverifiable", "source_probe_failed", func(d *stalenessDeps) {
			d.git = func(context.Context, string) (string, error) { return "", errors.New("git unavailable") }
		}},
		{"git timeout", "unverifiable", "source_probe_failed", func(d *stalenessDeps) {
			d.git = func(context.Context, string) (string, error) { return "", context.DeadlineExceeded }
		}},
		{"lookup failure", "unverifiable", "executable_unavailable", func(d *stalenessDeps) { d.executable = func() (string, error) { return "", os.ErrNotExist } }},
		{"stat failure", "unverifiable", "executable_unavailable", func(d *stalenessDeps) { d.stat = func(string) (os.FileInfo, error) { return nil, os.ErrNotExist } }},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			enableStalenessGuard(t)
			d := fixtureDeps(writeFakeBinary(t, "weft"))
			tt.change(&d)
			w := newStaleBinaryWatcherWithDeps(d)
			if tt.verdict != "current" {
				assertGuardRefusal(t, w, tt.verdict, tt.reason)
			} else if s := w.status(); s.freshness != "current" {
				t.Fatalf("want current: %+v", s)
			}
		})
	}
}

func fixtureGitEnv() []string {
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		if !strings.HasPrefix(k, "GIT_") {
			env = append(env, e)
		}
	}
	return env
}

func TestStaleBinaryWatcher_UncommittedEditsAreOutOfScope(t *testing.T) {
	enableStalenessGuard(t)
	root := t.TempDir()
	fixtureGit(t, root, "init", "-q")
	file := filepath.Join(root, "source.txt")
	if err := os.WriteFile(file, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "add", "source.txt")
	fixtureGit(t, root, "-c", "core.hooksPath=/dev/null", "commit", "-qm", "A")
	revision := fixtureGit(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(file, []byte("edit"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "PLAN.md"), []byte("untracked"), 0600); err != nil {
		t.Fatal(err)
	}
	w := provenanceFixtureWatcher(writeFakeBinary(t, "weft"), root, revision)
	if s := w.status(); s.freshness != "current" {
		t.Fatalf("uncommitted edits must not refuse: %+v", s)
	}
}

func TestStaleBinaryWatcher_CacheAndRecovery(t *testing.T) {
	enableStalenessGuard(t)
	path := writeFakeBinary(t, "weft")
	d := fixtureDeps(path)
	now := time.Now()
	d.now = func() time.Time { return now }
	stats, probes := 0, 0
	broken := false
	d.stat = func(p string) (os.FileInfo, error) {
		stats++
		if broken {
			return nil, os.ErrPermission
		}
		return os.Stat(p)
	}
	git := d.git
	d.git = func(c context.Context, r string) (string, error) { probes++; return git(c, r) }
	w := newStaleBinaryWatcherWithDeps(d)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); w.status() }()
	}
	wg.Wait()
	if stats != 1 || probes != 1 {
		t.Fatalf("startup/cached counts: stats=%d git=%d", stats, probes)
	}
	broken = true
	now = now.Add(stalenessCacheTTL)
	assertGuardRefusal(t, w, "unverifiable", "executable_unavailable")
	if stats != 2 || probes != 1 {
		t.Fatalf("error counts: %d %d", stats, probes)
	}
	broken = false
	if !w.status().refuses() {
		t.Fatal("error must remain cached")
	}
	now = now.Add(stalenessCacheTTL)
	if s := w.status(); s.freshness != "current" {
		t.Fatalf("recovery: %+v", s)
	}
	if stats != 3 || probes != 2 {
		t.Fatalf("recovery counts: %d %d", stats, probes)
	}
}

func TestStaleBinaryWatcher_DistributionStillEnforces(t *testing.T) {
	for _, stamp := range []bool{true, false} {
		t.Run(fmt.Sprint(stamp), func(t *testing.T) {
			enableStalenessGuard(t)
			path := writeFakeBinary(t, "weft")
			d := fixtureDeps(path)
			f := d.buildInfo
			d.buildInfo = func() (*debug.BuildInfo, bool) {
				b, ok := f()
				b.Settings[2].Value = "true"
				if !stamp {
					b.Main.Version = "v1.2.3"
					b.Main.Sum = "h1:fixture"
				}
				return b, ok
			}
			if stamp {
				d.releaseStamp = "release"
			}
			d.git = func(context.Context, string) (string, error) { t.Fatal("distribution probed source"); return "", nil }
			w := newStaleBinaryWatcherWithDeps(d)
			assertGuardRefusal(t, w, "unverifiable", "dirty_build")
			future := w.startTime.Add(3 * time.Second)
			if err := os.Chtimes(path, future, future); err != nil {
				t.Fatal(err)
			}
			w.mu.Lock()
			w.lastCheck = time.Time{}
			w.mu.Unlock()
			assertGuardRefusal(t, w, "stale", "binary_rebuilt_after_start")
		})
	}
}

func TestStaleBinaryWatcher_AdditionalMissingEvidence(t *testing.T) {
	for _, which := range []string{"revision", "invalid revision", "devel", "malformed version", "not git", "malformed output"} {
		t.Run(which, func(t *testing.T) {
			enableStalenessGuard(t)
			d := fixtureDeps(writeFakeBinary(t, "weft"))
			reason := "build_provenance_missing"
			f := d.buildInfo
			switch which {
			case "revision":
				d.buildInfo = func() (*debug.BuildInfo, bool) { b, ok := f(); b.Settings[1].Value = ""; return b, ok }
			case "invalid revision":
				d.buildInfo = func() (*debug.BuildInfo, bool) { b, ok := f(); b.Settings[1].Value = "not-a-revision"; return b, ok }
			case "devel", "malformed version":
				v := "(devel)"
				if which == "malformed version" {
					v = "custom"
				}
				d.buildInfo = func() (*debug.BuildInfo, bool) { return &debug.BuildInfo{Main: debug.Module{Version: v}}, true }
			case "not git":
				reason = "source_repository_invalid"
				d.git = func(context.Context, string) (string, error) { return "", errSourceRepository }
			case "malformed output":
				reason = "source_probe_failed"
				d.git = func(context.Context, string) (string, error) { return "garbage", nil }
			}
			assertGuardRefusal(t, newStaleBinaryWatcherWithDeps(d), "unverifiable", reason)
		})
	}
}

func TestStalenessGit_EnvironmentAndErrors(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, root, "init", "-q")
	fixtureGit(t, root, "-c", "core.hooksPath=/dev/null", "commit", "--allow-empty", "-qm", "A")
	revision := fixtureGit(t, root, "rev-parse", "HEAD")
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE"} {
		t.Setenv(k, "/not-the-fixture")
	}
	out, err := runStalenessGit(context.Background(), root)
	if err != nil || out != revision+"\n"+root+"\n" {
		t.Fatalf("probe: %q %v", out, err)
	}
	if _, err := runStalenessGit(context.Background(), filepath.Join(root, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing root: %v", err)
	}
	empty := t.TempDir()
	if _, err := runStalenessGit(context.Background(), empty); !errors.Is(err, errSourceRepository) {
		t.Fatalf("not repository: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := runStalenessGit(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestStaleBinaryWatcher_ReleaseLinkerStamp(t *testing.T) {
	if os.Getenv("WEFT_TEST_RELEASE_STAMP") == "" {
		// -X cannot be exercised in-process; a skipping test would let a broken
		// release stamp ship. Read the actual recipe to couple it to the Go symbol.
		makefile, err := os.ReadFile(filepath.Join("..", "..", "Makefile"))
		if err != nil {
			t.Fatal(err)
		}
		var recipe strings.Builder
		inRecipe := false
		for _, line := range strings.Split(string(makefile), "\n") {
			if line == "stage-and-build-host:" {
				inRecipe = true
				continue
			}
			if !inRecipe {
				continue
			}
			if strings.HasPrefix(line, "\t") {
				recipe.WriteString(line + "\n")
			} else if strings.TrimSpace(line) != "" && !strings.HasPrefix(line, "#") {
				break
			}
		}
		stamps := regexp.MustCompile(`-X\s+wefthq\.dev/weft/internal/mcp\.[A-Za-z_][A-Za-z0-9_]*=[^\s"']+`).FindAllString(recipe.String(), -1)
		if len(stamps) != 1 {
			t.Fatalf("stage-and-build-host: expected exactly one MCP -X stamp token, found %d", len(stamps))
		}
		goBinary, err := exec.LookPath("go")
		if err != nil {
			t.Fatalf("release stamp test requires go: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, goBinary, "test", "-count=1", "-v", "-run", "^TestStaleBinaryWatcher_ReleaseLinkerStamp$", "-ldflags", stamps[0], "wefthq.dev/weft/internal/mcp")
		cmd.Env = append(os.Environ(), "WEFT_TEST_RELEASE_STAMP=1")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("release stamp subprocess failed: %v (context: %v)\n%s", err, ctx.Err(), output)
		}
		t.Logf("release stamp subprocess:\n%s", output)
		return
	}
	enableStalenessGuard(t)
	d := fixtureDeps(writeFakeBinary(t, "weft"))
	d.releaseStamp = productionStalenessDeps().releaseStamp
	d.buildInfo = func() (*debug.BuildInfo, bool) { return nil, false }
	d.sourceLocation = func() string { return "trimmed/path.go" }
	d.git = func(context.Context, string) (string, error) {
		t.Fatal("release stamp did not suppress source probe")
		return "", nil
	}
	w := newStaleBinaryWatcherWithDeps(d)
	s := w.status()
	if s.freshness != "current" || s.mode != "distribution" || d.releaseStamp != "release" {
		t.Fatalf("stamp not effective: %q %+v", d.releaseStamp, s)
	}
	t.Logf("linked stamp=%s verdict=%s mode=%s with no source or VCS", d.releaseStamp, s.freshness, s.mode)
}

// Clear the unrelated harness opt-out and assert enforcement is actually active.
func enableStalenessGuard(t *testing.T) {
	t.Helper()
	t.Setenv(EnvDisableStalenessCheck, "")
	t.Cleanup(func() { assertStalenessGuardEnabled(t) })
	assertStalenessGuardEnabled(t)
}

func assertStalenessGuardEnabled(t *testing.T) {
	t.Helper()
	if os.Getenv(EnvDisableStalenessCheck) != "" {
		t.Fatalf("guard test is vacuous: %s must be empty", EnvDisableStalenessCheck)
	}
}

func TestStaleBinaryWatcher_LocalTaggedVersionIsSourceBound(t *testing.T) {
	enableStalenessGuard(t)
	d := fixtureDeps(writeFakeBinary(t, "weft"))
	original := d.buildInfo
	d.buildInfo = func() (*debug.BuildInfo, bool) {
		b, ok := original()
		b.Main.Version = "v1.2.3"
		b.Main.Sum = ""
		return b, ok
	}
	d.git = func(_ context.Context, root string) (string, error) {
		return strings.Repeat("b", 40) + "\n" + root + "\n", nil
	}
	w := newStaleBinaryWatcherWithDeps(d)
	if w.provenance.distribution || w.status().mode != "source" {
		t.Fatal("local tagged build with empty Main.Sum entered distribution mode")
	}
	assertGuardRefusal(t, w, "stale", "source_revision_mismatch")
}

func TestStalenessHardFailResult_MissingProvenanceRemedy(t *testing.T) {
	enableStalenessGuard(t)
	result := stalenessHardFailResult(stalenessStatus{freshness: "unverifiable", reason: "build_provenance_missing"})
	var payload map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(gomcp.TextContent).Text), &payload); err != nil {
		t.Fatal(err)
	}
	message := payload["message"].(string)
	for _, required := range []string{"weft daemon is stale:", "outside a Git checkout", "linked worktree", "Go 1.24.4", "-buildvcs=false", "make build", "WEFT_MCP_DISABLE_STALENESS_CHECK=1", "Fully exit and relaunch your MCP client"} {
		if !strings.Contains(message, required) {
			t.Errorf("missing %q in refusal: %s", required, message)
		}
	}
}

func developmentRecipe(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../Makefile")
	if err != nil {
		t.Fatal(err)
	}
	_, tail, found := strings.Cut(string(data), "build: stage-bundled-binary\n")
	if !found {
		t.Fatal("development build recipe missing")
	}
	recipe, _, _ := strings.Cut(tail, "\n\n")
	return recipe
}

func TestStaleBinaryWatcher_DevelopmentLinkerStamp(t *testing.T) {
	revision := strings.Repeat("a", 40)
	if os.Getenv("WEFT_TEST_DEVELOPMENT_STAMP") == "" {
		stamps := regexp.MustCompile(`-X\s+wefthq\.dev/weft/internal/mcp\.[A-Za-z_][A-Za-z0-9_]*=[^\s"']+`).FindAllString(developmentRecipe(t), -1)
		if len(stamps) != 3 {
			t.Fatalf("expected three development MCP stamps, got %v", stamps)
		}
		flags := strings.NewReplacer("$$weft_revision", revision, "$$weft_modified", "false", "$$weft_linked", "fixture").Replace(strings.Join(stamps, " "))
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		cmd := exec.CommandContext(ctx, "go", "test", "-count=1", "-run", "^TestStaleBinaryWatcher_DevelopmentLinkerStamp$", "-ldflags", flags, "wefthq.dev/weft/internal/mcp")
		cmd.Env = append(os.Environ(), "WEFT_TEST_DEVELOPMENT_STAMP=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("development linker coupling: %v\n%s", err, out)
		}
		return
	}
	enableStalenessGuard(t)
	d := fixtureDeps(writeFakeBinary(t, "weft"))
	production := productionStalenessDeps()
	d.revisionStamp, d.modifiedStamp = production.revisionStamp, production.modifiedStamp
	d.buildInfo = func() (*debug.BuildInfo, bool) { return nil, false }
	if production.linkedStamp != "fixture" || d.revisionStamp != revision || d.modifiedStamp != "false" {
		t.Fatalf("symbols not linked: %q %q", d.revisionStamp, d.modifiedStamp)
	}
	if s := newStaleBinaryWatcherWithDeps(d).status(); s.freshness != "current" || s.buildRevision != revision {
		t.Fatalf("linked development authority not effective: %+v", s)
	}
}

func TestStaleBinaryWatcher_DevelopmentStampRecipe(t *testing.T) {
	recipe := developmentRecipe(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	for _, scenario := range []string{"clean", "tracked", "staged", "untracked", "ignored", "linked", "no-repo", "status-failure", "redirected"} {
		t.Run(scenario, func(t *testing.T) {
			root, scratch := t.TempDir(), t.TempDir()
			write := func(path, body string, mode os.FileMode) {
				t.Helper()
				if err := os.WriteFile(path, []byte(body), mode); err != nil {
					t.Fatal(err)
				}
			}
			if helper, err := os.ReadFile("../scripts/development-go-build"); err == nil {
				helperPath := filepath.Join(root, "internal", "scripts", "development-go-build")
				if err := os.MkdirAll(filepath.Dir(helperPath), 0700); err != nil {
					t.Fatal(err)
				}
				write(helperPath, string(helper), 0600)
			} else if !os.IsNotExist(err) {
				t.Fatal(err)
			}
			revision, modified := "", ""
			if scenario != "no-repo" {
				fixtureGit(t, root, "init", "-q")
				write(filepath.Join(root, "source"), "original", 0600)
				write(filepath.Join(root, ".gitignore"), "ignored\n", 0600)
				fixtureGit(t, root, "add", ".")
				fixtureGit(t, root, "-c", "core.hooksPath=/dev/null", "commit", "-qm", "fixture")
				revision, modified = fixtureGit(t, root, "rev-parse", "HEAD"), "false"
				fixtureGit(t, root, "config", "status.showUntrackedFiles", "no")
			}
			switch scenario {
			case "tracked", "staged":
				write(filepath.Join(root, "source"), "edited", 0600)
				if scenario == "staged" {
					fixtureGit(t, root, "add", "source")
				}
				modified = "true"
			case "untracked":
				write(filepath.Join(root, "untracked"), "new", 0600)
				modified = "true"
			case "ignored":
				write(filepath.Join(root, "ignored"), "output", 0600)
			case "linked":
				linked := filepath.Join(scratch, "worktree")
				fixtureGit(t, root, "worktree", "add", "--detach", linked, "HEAD")
				root = linked
			case "status-failure":
				modified = "unknown"
			}
			bin := filepath.Join(scratch, "bin")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			capture := filepath.Join(scratch, "argv")
			write(filepath.Join(bin, "go"), "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$WEFT_CAPTURE\"\n", 0700)
			if scenario == "status-failure" {
				write(filepath.Join(bin, "git"), "#!/bin/sh\ncase \" $* \" in *' status '*) exit 1;; esac\nexec '"+realGit+"' \"$@\"\n", 0700)
			}
			makefile := filepath.Join(scratch, "Makefile")
			write(makefile, "build:\n"+recipe+"\n", 0600)
			cmd := exec.Command("make", "-f", makefile, "build", "VERSION=0.0.0-dev")
			cmd.Dir = root
			cmd.Env = append(fixtureGitEnv(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "WEFT_CAPTURE="+capture)
			if scenario == "redirected" {
				cmd.Env = append(cmd.Env, "GIT_DIR=/missing-redirect", "GIT_WORK_TREE=/missing-redirect", "GIT_INDEX_FILE=/missing-index")
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("actual recipe failed: %v\n%s", err, out)
			}
			data, err := os.ReadFile(capture)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(string(data), "\n")
			mode := "-buildvcs=auto"
			if scenario == "linked" || scenario == "no-repo" {
				mode = "-buildvcs=false"
			}
			if len(lines) < 5 || lines[0] != "build" || lines[1] != mode || lines[2] != "-ldflags" {
				t.Fatalf("unexpected go argv: %s", data)
			}
			want := "-X wefthq.dev/weft/internal/cli.Version=0.0.0-dev -X wefthq.dev/weft/internal/mcp.developmentBuildRevision=" + revision + " -X wefthq.dev/weft/internal/mcp.developmentBuildModified=" + modified
			want += " -X wefthq.dev/weft/internal/mcp.developmentBuildLinkedSource="
			if scenario == "linked" {
				if !strings.HasPrefix(lines[3], want+"v1.") {
					t.Fatalf("missing linked stamp %s", lines[3])
				}
			} else if lines[3] != want {
				t.Fatalf("stamp argv\ngot  %q\nwant %q", lines[3], want)
			}
		})
	}
}

func TestLinkedSourceCacheAndIdentity(t *testing.T) {
	enableStalenessGuard(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "install tree")
	main := filepath.Join(base, "primary tree")
	if err := os.Mkdir(main, 0700); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, main, "init", "-q")
	fixtureGit(t, main, "commit", "--allow-empty", "-qm", "base")
	rev := fixtureGit(t, main, "rev-parse", "HEAD")
	fixtureGit(t, main, "worktree", "add", "--detach", root, rev)
	d := fixtureDeps(writeFakeBinary(t, "weft"))
	d.sourceLocation = func() string { return filepath.Join(root, "internal", "mcp", "file.go") }
	d.revisionStamp, d.modifiedStamp = rev, "false"
	d.buildInfo = func() (*debug.BuildInfo, bool) { return nil, false }
	cmd := exec.Command("sh", "../scripts/development-go-build", root, "--linked-source", rev)
	cmd.Env = append(os.Environ(), "GIT_DIR=/missing")
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		t.Fatalf("stamp: %s %v", out, err)
	}
	d.linkedStamp = strings.TrimSuffix(string(out), "\n")
	now := time.Now()
	d.now = func() time.Time { return now }
	d.git = runStalenessGit
	t.Setenv("GIT_DIR", "/missing")
	w := newStaleBinaryWatcherWithDeps(d)
	if w.status().refuses() {
		t.Fatal(w.status())
	}
	fixtureGit(t, main, "worktree", "move", root, root+" moved")
	now = now.Add(stalenessCacheTTL)
	assertGuardRefusal(t, w, string(freshness.StateUnverifiable), string(freshness.ReasonSourceRepositoryInvalid))
	fixtureGit(t, main, "worktree", "remove", root+" moved")
	now = now.Add(stalenessCacheTTL)
	if s := w.status(); s.refuses() || s.sourceRevision != rev || s.commonDir == "" {
		t.Fatal(s)
	}
	fixtureGit(t, main, "commit", "--allow-empty", "-qm", "advance")
	if w.status().refuses() {
		t.Fatal("cache not retained")
	}
	now = now.Add(stalenessCacheTTL)
	assertGuardRefusal(t, w, string(freshness.StateStale), string(freshness.ReasonSourceRevisionMismatch))
	if err := os.Rename(main, main+".old"); err != nil {
		t.Fatal(err)
	}
	fixtureGit(t, base, "clone", "-q", main+".old", main)
	fixtureGit(t, main, "checkout", "--detach", rev)
	now = now.Add(stalenessCacheTTL)
	assertGuardRefusal(t, w, string(freshness.StateUnverifiable), string(freshness.ReasonSourceRepositoryInvalid))
	d.linkedStamp += ".extra"
	assertGuardRefusal(t, newStaleBinaryWatcherWithDeps(d), string(freshness.StateUnverifiable), string(freshness.ReasonBuildProvenanceInvalid))
}
