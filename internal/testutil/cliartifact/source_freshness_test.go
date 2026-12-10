package cliartifact

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSourceProofFreshness(t *testing.T) {
	info, e := os.Stat(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	_, native := digestFileIdentity(info)
	repeatHashes := int64(0)
	if !native {
		repeatHashes = 1
	}

	t.Run("query_race_publication", func(t *testing.T) {
		before := sourceSnapshot{Paths: map[string]sourceStamp{}, Ignored: map[string]bool{"stale-query": true}}
		after := sourceSnapshot{Paths: map[string]sourceStamp{}, Ignored: map[string]bool{}}
		if stableSourceSnapshots(before, after) {
			t.Fatal("source_cache_refused: inconsistent query snapshot published")
		}
		if !stableSourceSnapshots(after, after) {
			t.Fatal("source_cache_refused: stable snapshot rejected")
		}
	})
	for _, change := range []string{"ambient", "ignore", "index", "source", "new_directory", "git_identity"} {
		t.Run(change, func(t *testing.T) {
			g, err := captureSourceGit(filepath.Join(t.TempDir(), "home"))
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			if out, e := g.output(t.Context(), root, "init", "-q"); e != nil {
				t.Fatalf("init: %v %s", e, out)
			}
			owner, err := os.OpenRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = owner.Close() }()
			write := func(name, value string) {
				t.Helper()
				if e := owner.WriteFile(name, []byte(value), 0600); e != nil {
					t.Fatal(e)
				}
			}
			write("visible.go", "package fixture\n")
			sha, err := sourceDigestWithGit(t.Context(), root, g)
			if err != nil {
				t.Fatal(err)
			}
			c := BuildContext{Root: root, SourceGit: g, SourceSHA: sha}
			if e := validateSourceOnce(c); e != nil {
				t.Fatal(e)
			}
			before := proofMetrics.sourceHashes.Load()
			if e := validateSourceOnce(c); e != nil {
				t.Fatal(e)
			}
			afterRepeat := proofMetrics.sourceHashes.Load()
			if got := afterRepeat - before; got != repeatHashes {
				t.Errorf("source_cache_refused: unchanged source hashes=%d want=%d", got, repeatHashes)
			}
			switch change {
			case "ambient":
				t.Setenv("HOME", t.TempDir())
				t.Setenv("PATH", t.TempDir())
				t.Setenv("GIT_DIR", t.TempDir())
				t.Setenv("GIT_INDEX_FILE", filepath.Join(t.TempDir(), "index"))
				t.Setenv("GIT_CONFIG_COUNT", "1")
				t.Setenv("GIT_CONFIG_KEY_0", "core.excludesFile")
				t.Setenv("GIT_CONFIG_VALUE_0", "/missing")
			case "ignore":
				write(".gitignore", "unrelated.go\n")
			case "index":
				if out, e := g.output(t.Context(), root, "add", "visible.go"); e != nil {
					t.Fatalf("add: %v %s", e, out)
				}
			case "source":
				write("visible.go", "package altered\n")
			case "new_directory":
				if e := owner.Mkdir("nested", 0700); e != nil {
					t.Fatal(e)
				}
				write("nested/new.go", "package nested\n")
			case "git_identity":
				if !native {
					if _, e := stampSourcePath(root); e == nil {
						t.Fatal("unavailable identity was cached")
					}
					return
				}

				// Rebuild identical Git bytes at a new inode; bind a private executable,
				// never modify the installed toolchain.
				raw, e := os.ReadFile(g.Path)
				if e != nil {
					t.Fatal(e)
				}
				path := filepath.Join(t.TempDir(), "git")
				if e = os.WriteFile(path, raw, 0700); e != nil { // #nosec G703 -- path is a test-owned TempDir root joined with the fixed fixture name git, never external input.
					t.Fatal(e)
				}
				c.SourceGit.Path = path
				c.SourceGit.SHA = g.SHA
				// A copied platform Git may depend on its installation. Metadata invalidation
				// is independently observed here without executing the displaced copy.
				snap, e := captureSourceSnapshot(BuildContext{Root: root, SourceGit: g})
				if e != nil {
					t.Fatal(e)
				}
				original, e := stampSourcePath(path)
				if e != nil {
					t.Fatal(e)
				}
				snap.Paths[path] = original
				if e = os.Remove(path); e != nil {
					t.Fatal(e)
				}
				if snap.fresh() {
					t.Fatal("source_cache_refused: Git identity change ignored")
				}
				return
			}
			err = validateSourceOnce(c)
			altered := change == "source" || change == "new_directory"
			if altered && err == nil {
				t.Fatal("source_cache_refused: changed source accepted")
			}
			if !altered && err != nil {
				t.Fatal(err)
			}
			want := int64(1)
			if change == "ambient" || runtime.GOOS == "linux" && (change == "ignore" || change == "index") {
				want = repeatHashes
			}
			got := proofMetrics.sourceHashes.Load() - afterRepeat
			refusedByExactComparison := runtime.GOOS == "linux" && change == "source" && got == 0
			if got != want && !refusedByExactComparison {
				t.Errorf("source_cache_refused: source hashes after %s=%d want=%d", change, got, want)
			}
		})
	}
	t.Run("include_uses_uncached_validation", func(t *testing.T) {
		g, e := captureSourceGit(filepath.Join(t.TempDir(), "home"))
		if e != nil {
			t.Fatal(e)
		}
		root := t.TempDir()
		if _, e = g.output(context.Background(), root, "init", "-q"); e != nil {
			t.Fatal(e)
		}
		cmd := exec.Command(g.Path, "--version")
		cmd.Env = g.Environment
		if _, e = cmd.Output(); e != nil {
			t.Fatal(e)
		}
		// A missing include is legal Git policy, but cannot enter the fast proof.
		if _, e = g.output(t.Context(), root, "config", "include.path", "missing"); e != nil {
			t.Fatal(e)
		}
		sha, e := sourceDigestWithGit(t.Context(), root, g)
		if e != nil {
			t.Fatal(e)
		}
		c := BuildContext{Root: root, SourceGit: g, SourceSHA: sha}
		before := proofMetrics.sourceHashes.Load()
		for range 2 {
			if e = validateSourceOnce(c); e != nil {
				t.Fatal(e)
			}
		}
		want := int64(2)
		if runtime.GOOS == "linux" {
			want = 1
		}
		if got := proofMetrics.sourceHashes.Load() - before; got != want {
			t.Fatalf("include policy source hashes=%d want=%d", got, want)
		}
	})
}

// TestSourceGitDirectoryDisturbanceWitness reproduces the intermittent
// driver_cache_refused shape deterministically: a transient entry in the git
// directory (index.lock, as a concurrent git command takes) changes the '.' stamp
// captureSourceSnapshot records. The policy is chosen from requireVerifiedContent
// so the test cannot drift from production: the stamp-snapshot policy must miss,
// and the miss must carry a witness naming the git directory; the content policy
// ignores the stamp, re-checks the roster and current bytes, and must still refuse
// a same-size rewrite.
func TestSourceGitDirectoryDisturbanceWitness(t *testing.T) {
	info, e := os.Stat(t.TempDir())
	if e != nil {
		t.Fatal(e)
	}
	if _, native := digestFileIdentity(info); !native {
		t.Skip("native identity required to cache a git-directory stamp")
	}
	g, err := captureSourceGit(filepath.Join(t.TempDir(), "home"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if out, e := g.output(t.Context(), root, "init", "-q"); e != nil {
		t.Fatalf("init: %v %s", e, out)
	}
	owner, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = owner.Close() }()
	if e := owner.WriteFile("visible.go", []byte("package fixture\n"), 0600); e != nil {
		t.Fatal(e)
	}
	if out, e := g.output(t.Context(), root, "add", "visible.go"); e != nil {
		t.Fatalf("add: %v %s", e, out)
	}
	sha, err := sourceDigestWithGit(t.Context(), root, g)
	if err != nil {
		t.Fatal(err)
	}
	c := BuildContext{Root: root, SourceGit: g, SourceSHA: sha}
	key := contextDigest(c)
	t.Cleanup(func() {
		sourceProofs.Lock()
		defer sourceProofs.Unlock()
		delete(sourceProofs.snapshots, key)
	})
	if e := validateSourceOnce(c); e != nil {
		t.Fatal(e)
	}
	raw, e := g.output(t.Context(), root, "rev-parse", "--absolute-git-dir")
	if e != nil {
		t.Fatal(e)
	}
	gitDir := trimSourceLineEnding(string(raw))
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(root, gitDir)
	}
	before := proofMetrics.sourceHashes.Load()
	witnessBefore := sourceWitnessTotal()
	rostersBefore := proofMetrics.sourceRosters.Load()
	comparisonsBefore := proofMetrics.sourceComparisons.Load()
	lock := filepath.Join(gitDir, "index.lock")
	if e := os.WriteFile(lock, []byte("disturbance"), 0600); e != nil { // #nosec G703 -- test-owned git directory under t.TempDir, never external input.
		t.Fatal(e)
	}
	if e := os.Remove(lock); e != nil {
		t.Fatal(e)
	}
	if e := validateSourceOnce(c); e != nil {
		t.Fatal(e)
	}

	if requireVerifiedContent() {
		// Content policy: the git-directory stamp is not consulted; the disturbed
		// call re-checks the roster and the current bytes and does not re-hash.
		if got := proofMetrics.sourceHashes.Load() - before; got != 0 {
			t.Fatalf("source_cache_refused: content-policy git-directory disturbance hashes=%d want=0", got)
		}
		if got := sourceWitnessTotal() - witnessBefore; got != 0 {
			t.Fatalf("source_cache_refused: content-policy git-directory disturbance witnesses=%d want=0", got)
		}
		if got, matched := proofMetrics.sourceRosters.Load()-rostersBefore, proofMetrics.sourceComparisons.Load()-comparisonsBefore; got != 1 || matched != 1 {
			t.Fatalf("source_cache_refused: content-policy disturbance rosters=%d comparisons=%d want=1 each", got, matched)
		}
		// A same-size rewrite of the tracked file must still be refused, so this
		// arm cannot pass vacuously.
		if e := owner.WriteFile("visible.go", []byte("package altered\n"), 0600); e != nil {
			t.Fatal(e)
		}
		if err := validateSourceOnce(c); err == nil || !strings.Contains(err.Error(), "source changed after context capture") {
			t.Fatalf("source_cache_refused: content-policy rewrite not refused: %v", err)
		}
		return
	}

	// Snapshot policy: the git-directory stamp change re-hashes exactly once and
	// the miss carries a witness naming the git directory.
	if got := proofMetrics.sourceHashes.Load() - before; got != 1 {
		t.Fatalf("source_cache_refused: git-directory disturbance hashes=%d want=1", got)
	}
	witnesses := sourceWitnessesSince(witnessBefore)
	if len(witnesses) == 0 {
		t.Fatal("source_cache_refused: git-directory repeat rehashed with no witness")
	}
	namedGitDir := false
	canonical := func(path string) string {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return filepath.Clean(path)
		}
		return resolved
	}
	gitDirCanonical := canonical(gitDir)
	for _, w := range witnesses {
		t.Logf("source witness: path=%s wanted=%+v observed=%+v err=%v", w.Path, w.Wanted, w.Observed, w.Err)
		if canonical(w.Path) == gitDirCanonical {
			namedGitDir = true
		}
	}
	if !namedGitDir {
		t.Fatalf("source_cache_refused: witness did not name the git directory %s: %+v", gitDir, witnesses)
	}
}

func TestSourceProofSameStampRewrite(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux source revalidation policy")
	}
	root := t.TempDir()
	logRewriteMount(t, root)
	git, err := captureSourceGit(filepath.Join(t.TempDir(), "home"))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := git.output(t.Context(), root, "init", "-q"); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	file := openRewriteFile(t, filepath.Join(root, "source.go"))
	good, changed := []byte("package fixture\n"), []byte("package altered\n")
	writeRewriteFile(t, file, good)
	if out, err := git.output(t.Context(), root, "add", "source.go"); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	sha, err := sourceDigestWithGit(t.Context(), root, git)
	if err != nil {
		t.Fatal(err)
	}
	c := BuildContext{Root: root, SourceGit: git, SourceSHA: sha}
	key := contextDigest(c)
	t.Cleanup(func() {
		sourceProofs.Lock()
		defer sourceProofs.Unlock()
		delete(sourceProofs.snapshots, key)
	})
	if err := validateSourceOnce(c); err != nil {
		t.Fatal(err)
	}
	_, before, _ := statRewriteFile(t, file)
	writeRewriteFile(t, file, changed)
	_, after, native := statRewriteFile(t, file)
	logRewriteIdentity(t, before, after)
	if !native || before.dev != after.dev || before.inode != after.inode || before.size != after.size {
		t.Fatal("rewrite did not preserve device, inode and size")
	}
	changedSHA, err := sourceDigestWithGit(t.Context(), root, git)
	if err != nil || changedSHA == sha {
		t.Fatalf("fixture did not change the source digest: before=%s after=%s err=%v", sha, changedSHA, err)
	}
	snapshot, err := captureSourceSnapshot(c)
	if err != nil {
		t.Fatal(err)
	}
	if stamp, ok := snapshot.Paths[file.Name()]; !ok || stamp.Identity != after || !snapshot.fresh() {
		t.Fatal("fixture did not produce a matching source snapshot")
	}
	sourceProofs.Lock()
	sourceProofs.snapshots[key] = snapshot
	sourceProofs.Unlock()
	t.Logf("replayed current source stamps under the original context: verified_sha256=%s current_sha256=%s", sha, changedSHA)
	hashes := proofMetrics.sourceHashes.Load()
	if err := validateSourceOnce(c); err == nil || !strings.Contains(err.Error(), "source changed after context capture") {
		t.Errorf("stale source proof accepted or misclassified: err=%v", err)
	}
	if got := proofMetrics.sourceHashes.Load() - hashes; got != 1 {
		t.Errorf("changed source hashes=%d want=1", got)
	}
	writeRewriteFile(t, file, good)
	if err := validateSourceOnce(c); err != nil {
		t.Fatalf("restored source refused: %v", err)
	}
}

func TestSourceSparsePolicyIsUncached(t *testing.T) {
	g, e := captureSourceGit(filepath.Join(t.TempDir(), "home"))
	if e != nil {
		t.Fatal(e)
	}
	root := t.TempDir()
	if _, e = g.output(t.Context(), root, "init", "-q"); e != nil {
		t.Fatal(e)
	}
	if _, e = g.output(t.Context(), root, "config", "index.sparse", "true"); e != nil {
		t.Fatal(e)
	}
	sha, e := sourceDigestWithGit(t.Context(), root, g)
	if e != nil {
		t.Fatal(e)
	}
	c := BuildContext{Root: root, SourceGit: g, SourceSHA: sha}
	before := proofMetrics.sourceHashes.Load()
	for range 2 {
		if e = validateSourceOnce(c); e != nil {
			t.Fatal(e)
		}
	}
	want := int64(2)
	if runtime.GOOS == "linux" {
		want = 1
	}
	if got := proofMetrics.sourceHashes.Load() - before; got != want {
		t.Fatalf("sparse policy source hashes=%d want=%d", got, want)
	}
}

func TestLinuxSourceWarmWork(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux exact comparison")
	}
	root := t.TempDir()
	git, err := captureSourceGit(filepath.Join(t.TempDir(), "home"))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := git.output(t.Context(), root, "init", "-q"); err != nil {
		t.Fatalf("git init: %v: %s", err, out)
	}
	writeRewriteFile(t, openRewriteFile(t, filepath.Join(root, "input.go")), []byte("package fixture\n"))
	sha, err := sourceDigestWithGit(t.Context(), root, git)
	if err != nil {
		t.Fatal(err)
	}
	c := BuildContext{Root: root, SourceGit: git, SourceSHA: sha}
	before := proofMetrics.sourceHashes.Load()
	if err := validateSourceOnce(c); err != nil {
		t.Fatal(err)
	}
	if got := proofMetrics.sourceHashes.Load() - before; got != 1 {
		t.Fatalf("cold source hashes=%d want=1", got)
	}
	before = proofMetrics.sourceHashes.Load()
	rosters, comparisons := proofMetrics.sourceRosters.Load(), proofMetrics.sourceComparisons.Load()
	for range 8 {
		if err := validateSourceOnce(c); err != nil {
			t.Fatal(err)
		}
	}
	if got := proofMetrics.sourceHashes.Load() - before; got != 0 {
		t.Fatalf("warm source hashes=%d want=0 across eight source decisions", got)
	}
	if got, matched := proofMetrics.sourceRosters.Load()-rosters, proofMetrics.sourceComparisons.Load()-comparisons; got != 8 || matched != 8 {
		t.Fatalf("warm source rosters=%d comparisons=%d want=8 each", got, matched)
	}
	key := contextDigest(c)
	linuxSourceProofs.Lock()
	prior := linuxSourceProofs.entries[key]
	linuxSourceProofs.Unlock()
	if prior == nil || len(prior.dirs[root]) != 1 {
		t.Fatal("missing exact source reference")
	}
	input := openRewriteFile(t, filepath.Join(root, "input.go"))
	writeRewriteFile(t, input, []byte("package altered\n"))
	_, changed, _ := statRewriteFile(t, input)
	// Replay a matching identity with an independently changed file.
	prior.dirs[root][0].key = changed
	before = proofMetrics.sourceHashes.Load()
	if err := validateSourceOnce(c); err == nil || !strings.Contains(err.Error(), "source changed after context capture") {
		t.Fatalf("same-key changed source accepted: %v", err)
	}
	if got := proofMetrics.sourceHashes.Load() - before; got != 0 {
		t.Fatalf("same-key comparison hashed source %d times", got)
	}
	writeRewriteFile(t, input, []byte("package fixture\n"))
	if err := validateSourceOnce(c); err != nil {
		t.Fatal(err)
	}
	writeRewriteFile(t, openRewriteFile(t, filepath.Join(root, ".gitignore")), []byte("input.go\n"))
	before = proofMetrics.sourceHashes.Load()
	if err := validateSourceOnce(c); err == nil {
		t.Fatal("changed Git roster accepted")
	}
	if got := proofMetrics.sourceHashes.Load() - before; got != 1 {
		t.Fatalf("changed roster source hashes=%d want=1", got)
	}
}
