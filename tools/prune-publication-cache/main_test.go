package main

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

const (
	currentDigest = "a1b2c3d4a1b2c3d4a1b2c3d4a1b2c3d4a1b2c3d4"
	staleDigest   = "e5f6a7b8e5f6a7b8e5f6a7b8e5f6a7b8e5f6a7b8"
)

// fixture is a synthetic module cache: a publication root with a current-digest
// directory, a stale digest directory holding a read-only subdirectory and
// read-only file, a symlink child pointing at a directory outside, a plain-file
// child, and a sibling directory next to the publication root.
type fixture struct {
	base    string
	pub     string
	current string
	stale   string
	outside string
	sibling string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	root := t.TempDir()
	base := filepath.Join(root, "modcache")
	pub := filepath.Join(base, ".weft-publication")
	if err := os.MkdirAll(pub, 0o755); err != nil {
		t.Fatal(err)
	}
	current := filepath.Join(pub, currentDigest)
	if err := os.MkdirAll(current, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(current, "keep.txt"), []byte("current"), 0o644); err != nil {
		t.Fatal(err)
	}

	stale := filepath.Join(pub, staleDigest)
	readOnlyDir := filepath.Join(stale, "cache", "download", "example.invalid", "mod", "@v")
	if err := os.MkdirAll(readOnlyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(readOnlyDir, "v1.0.0.mod"), []byte("module example.invalid/mod\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	// A module cache has read-only directories; removing them needs the
	// owner-writable pass. Make the two directories that gate removal read-only.
	if err := os.Chmod(readOnlyDir, 0o500); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(stale, "cache"), 0o500); err != nil {
		t.Fatal(err)
	}

	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(pub, "linked-outside")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pub, "stray-file"), []byte("stray"), 0o644); err != nil {
		t.Fatal(err)
	}

	sibling := filepath.Join(base, "sibling")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sibling, "keep.txt"), []byte("sibling"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Restore write permission so t.TempDir can clean up if an assertion fails
	// while a read-only directory is still present.
	t.Cleanup(func() {
		makeWritable(pub)
		makeWritable(sibling)
	})
	return fixture{base: base, pub: pub, current: current, stale: stale, outside: outside, sibling: sibling}
}

func runTool(t *testing.T, args ...string) (rc int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	rc = run(args, &out, &errOut)
	return rc, out.String(), errOut.String()
}

func TestPrunePublicationCacheRemovesStaleSkipsUnexpected(t *testing.T) {
	f := newFixture(t)
	code, out, errOut := runTool(t, "-cache-path="+filepath.Join(f.pub, currentDigest))
	if code != 1 {
		t.Fatalf("exit = %d, want 1 (the symlink and non-directory children are findings); stdout=%s stderr=%s", code, out, errOut)
	}

	if _, err := os.Stat(f.stale); !os.IsNotExist(err) {
		t.Fatalf("read-only stale digest still present after prune: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.current, "keep.txt")); err != nil {
		t.Fatalf("current digest was removed: %v", err)
	}
	link, err := os.Lstat(filepath.Join(f.pub, "linked-outside"))
	if err != nil || link.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("symlink child changed: info=%v err=%v", link, err)
	}
	if data, err := os.ReadFile(filepath.Join(f.outside, "keep.txt")); err != nil || string(data) != "outside" {
		t.Fatalf("symlink target changed: data=%q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(f.sibling, "keep.txt")); err != nil {
		t.Fatalf("sibling beside the publication root changed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.pub, "stray-file")); err != nil {
		t.Fatalf("non-directory child changed: %v", err)
	}

	if !strings.Contains(out, "removed "+staleDigest) {
		t.Fatalf("stdout lacks the removal line:\n%s", out)
	}
	if !strings.Contains(out, "kept "+currentDigest) {
		t.Fatalf("stdout lacks the kept line:\n%s", out)
	}
	if !strings.Contains(errOut, "skipped symlink") || !strings.Contains(errOut, "skipped non-directory") {
		t.Fatalf("stderr lacks the skip reports:\n%s", errOut)
	}
}

func TestPrunePublicationCacheDryRunRemovesNothing(t *testing.T) {
	f := newFixture(t)
	code, out, errOut := runTool(t, "-cache-path="+filepath.Join(f.pub, currentDigest), "-dry-run")
	if code != 1 {
		t.Fatalf("exit = %d, want 1 (skips remain findings); stdout=%s stderr=%s", code, out, errOut)
	}
	for _, path := range []string{f.stale, f.current, filepath.Join(f.pub, "linked-outside"), f.outside, f.sibling} {
		if _, err := os.Lstat(path); err != nil {
			t.Fatalf("dry run removed %s: %v", path, err)
		}
	}
	if !strings.Contains(out, "would remove "+staleDigest) {
		t.Fatalf("dry run did not report the stale digest:\n%s", out)
	}
	if strings.Contains(out, "removed "+staleDigest) {
		t.Fatalf("dry run claimed a removal:\n%s", out)
	}
}

func TestPrunePublicationCacheDryRunEnvRemovesNothing(t *testing.T) {
	f := newFixture(t)
	t.Setenv("PRUNE_DRY_RUN", "1")
	code, out, _ := runTool(t, "-cache-path="+filepath.Join(f.pub, currentDigest))
	if code != 1 {
		t.Fatalf("exit = %d, want 1; stdout=%s", code, out)
	}
	if _, err := os.Stat(f.stale); err != nil {
		t.Fatalf("PRUNE_DRY_RUN removed the stale digest: %v", err)
	}
	if !strings.Contains(out, "would remove "+staleDigest) {
		t.Fatalf("PRUNE_DRY_RUN did not report the stale digest:\n%s", out)
	}
}

func TestPrunePublicationCacheMissingRootIsNoOp(t *testing.T) {
	base := filepath.Join(t.TempDir(), "modcache")
	if err := os.MkdirAll(base, 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := runTool(t, "-cache-path="+filepath.Join(base, ".weft-publication", currentDigest))
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "kept "+currentDigest+" (not present)") {
		t.Fatalf("no-op did not report the kept digest:\n%s", out)
	}
}

func TestPrunePublicationCacheRefusesUnusableRoot(t *testing.T) {
	t.Run("relative cache path", func(t *testing.T) {
		code, _, errOut := runTool(t, "-cache-path="+filepath.Join("modcache", publicationDirName, currentDigest))
		if code != 2 || !strings.Contains(errOut, "not absolute") {
			t.Fatalf("exit=%d stderr=%s, want exit 2 refusing a relative path", code, errOut)
		}
	})
	t.Run("publication root parent is missing", func(t *testing.T) {
		base := filepath.Join(t.TempDir(), "gone")
		code, _, errOut := runTool(t, "-cache-path="+filepath.Join(base, ".weft-publication", currentDigest))
		if code != 2 || !strings.Contains(errOut, "missing its parent") {
			t.Fatalf("exit=%d stderr=%s, want exit 2 naming the missing parent", code, errOut)
		}
	})
	t.Run("publication root is a symlink", func(t *testing.T) {
		base := filepath.Join(t.TempDir(), "modcache")
		if err := os.MkdirAll(base, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(t.TempDir(), filepath.Join(base, ".weft-publication")); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := runTool(t, "-cache-path="+filepath.Join(base, ".weft-publication", currentDigest))
		if code != 2 || !strings.Contains(errOut, "symlink") {
			t.Fatalf("exit=%d stderr=%s, want exit 2 refusing the symlink", code, errOut)
		}
	})
	t.Run("publication root is a file", func(t *testing.T) {
		base := filepath.Join(t.TempDir(), "modcache")
		if err := os.MkdirAll(base, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(base, ".weft-publication"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		code, _, errOut := runTool(t, "-cache-path="+filepath.Join(base, ".weft-publication", currentDigest))
		if code != 2 || !strings.Contains(errOut, "not a directory") {
			t.Fatalf("exit=%d stderr=%s, want exit 2 refusing a non-directory", code, errOut)
		}
	})
}

func TestPrunePublicationCacheRefusesWrongRoot(t *testing.T) {
	t.Run("plain module cache path", func(t *testing.T) {
		root := t.TempDir()
		pkg := filepath.Join(root, "pkg")
		mustMkdir(t, filepath.Join(pkg, "mod"))
		mustMkdir(t, filepath.Join(pkg, "other"))
		before := snapshotTree(t, pkg)

		code, _, errOut := runTool(t, "-cache-path="+filepath.Join(pkg, "mod"))
		if code != 2 || !strings.Contains(errOut, "not directly under") {
			t.Fatalf("exit=%d stderr=%s, want exit 2 refusing a plain module-cache path", code, errOut)
		}
		// The sibling directories next to mod must be untouched.
		requireTreeUnchanged(t, pkg, before)
	})

	t.Run("parent is publication root but base is not a digest", func(t *testing.T) {
		base := filepath.Join(t.TempDir(), "modcache")
		pub := filepath.Join(base, publicationDirName)
		mustMkdir(t, filepath.Join(pub, "not-a-digest"))
		before := snapshotTree(t, base)

		code, _, errOut := runTool(t, "-cache-path="+filepath.Join(pub, "not-a-digest"))
		if code != 2 || !strings.Contains(errOut, "40-character lowercase hex") {
			t.Fatalf("exit=%d stderr=%s, want exit 2 refusing a non-digest base", code, errOut)
		}
		requireTreeUnchanged(t, base, before)
	})

	t.Run("relative and unclean paths", func(t *testing.T) {
		tmp := t.TempDir()
		pub := filepath.Join(tmp, "modcache", publicationDirName)
		mustMkdir(t, filepath.Join(pub, currentDigest))
		before := snapshotTree(t, tmp)

		relative := filepath.Join("modcache", publicationDirName, currentDigest)
		code, _, errOut := runTool(t, "-cache-path="+relative)
		if code != 2 || !strings.Contains(errOut, "not absolute") {
			t.Fatalf("relative: exit=%d stderr=%s, want exit 2 refusing it", code, errOut)
		}
		requireTreeUnchanged(t, tmp, before)

		unclean := tmp + "/modcache/../modcache/" + publicationDirName + "/" + currentDigest
		code, _, errOut = runTool(t, "-cache-path="+unclean)
		if code != 2 || !strings.Contains(errOut, "not clean") {
			t.Fatalf("unclean: exit=%d stderr=%s, want exit 2 refusing it", code, errOut)
		}
		requireTreeUnchanged(t, tmp, before)
	})
}

func TestPrunePublicationCacheRefusesPlainModuleCacheFromScript(t *testing.T) {
	root := t.TempDir()
	pkg := filepath.Join(root, "pkg")
	mod := filepath.Join(pkg, "mod")
	mustMkdir(t, mod)
	mustMkdir(t, filepath.Join(pkg, "other"))
	before := snapshotTree(t, pkg)

	fakeRepo := t.TempDir()
	writeStubPublicationCache(t, fakeRepo, "#!/bin/sh\nset -eu\nprintf '%s\\n' '"+mod+"'\n")
	t.Chdir(fakeRepo)

	code, _, errOut := runTool(t)
	if code != 2 || !strings.Contains(errOut, "not directly under") {
		t.Fatalf("exit=%d stderr=%s, want exit 2 refusing the script's plain module-cache path", code, errOut)
	}
	requireTreeUnchanged(t, pkg, before)
}

func TestCurrentCachePathStripsPublishedModulesEnv(t *testing.T) {
	fakeRepo := t.TempDir()
	valid := filepath.Join(fakeRepo, "modcache", publicationDirName, currentDigest)
	writeStubPublicationCache(t, fakeRepo, "#!/bin/sh\nset -eu\n"+
		"if [ -n \"${"+publishedModulesEnv+":-}\" ]; then\n"+
		"  echo \"child saw "+publishedModulesEnv+"\" >&2\n"+
		"  exit 9\n"+
		"fi\n"+
		"printf '%s\\n' '"+valid+"'\n")
	t.Setenv(publishedModulesEnv, "1")

	got, err := currentCachePathIn(fakeRepo)
	if err != nil {
		t.Fatalf("resolver failed with %s in the parent, so the child saw it: %v", publishedModulesEnv, err)
	}
	if got != valid {
		t.Fatalf("resolver returned %q, want %q", got, valid)
	}
}

func TestPrunePublicationCacheSkipsNonDigestChild(t *testing.T) {
	base := filepath.Join(t.TempDir(), "modcache")
	pub := filepath.Join(base, publicationDirName)
	mustMkdir(t, pub)
	mustMkdir(t, filepath.Join(pub, currentDigest))
	mustMkdir(t, filepath.Join(pub, "not-a-digest"))
	before := snapshotTree(t, base)

	code, _, errOut := runTool(t, "-cache-path="+filepath.Join(pub, currentDigest))
	if code != 1 {
		t.Fatalf("exit=%d, want 1 (non-digest child is a finding); stderr=%s", code, errOut)
	}
	if !strings.Contains(errOut, "skipped non-digest") {
		t.Fatalf("stderr lacks the non-digest skip report:\n%s", errOut)
	}
	if _, err := os.Stat(filepath.Join(pub, "not-a-digest")); err != nil {
		t.Fatalf("non-digest child was removed: %v", err)
	}
	requireTreeUnchanged(t, base, before)
}

// writeStubPublicationCache writes a fake repository root whose
// internal/scripts/publication-cache is the supplied executable script.
func writeStubPublicationCache(t *testing.T, root, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module fake\n\ngo 1.27.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "internal", "scripts")
	mustMkdir(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "publication-cache"), []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
}

func mustMkdir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
}

// snapshotTree records every path under dir with its kind and permission bits,
// using root-scoped APIs only: it never follows a symlink and never touches a
// path outside dir.
func snapshotTree(t *testing.T, dir string) []string {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	var out []string
	var walk func(name, rel string)
	walk = func(name, rel string) {
		info, err := root.Lstat(name)
		if err != nil {
			t.Fatalf("lstat %s: %v", name, err)
		}
		kind := "file"
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			kind = "link"
		case info.IsDir():
			kind = "dir"
		}
		out = append(out, rel+"|"+kind+"|"+info.Mode().Perm().String())
		if !info.IsDir() {
			return
		}
		dirFile, err := root.Open(name)
		if err != nil {
			t.Fatalf("open %s: %v", name, err)
		}
		entries, err := dirFile.ReadDir(-1)
		_ = dirFile.Close()
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		for _, entry := range entries {
			child := entry.Name()
			childRel := child
			if rel != "." {
				childRel = rel + "/" + child
			}
			walk(filepath.Join(name, child), childRel)
		}
	}
	walk(".", ".")
	sort.Strings(out)
	return out
}

func requireTreeUnchanged(t *testing.T, dir string, before []string) {
	t.Helper()
	if len(before) == 0 {
		t.Fatalf("snapshot of %s is empty; the unchanged assertion would be vacuous", dir)
	}
	after := snapshotTree(t, dir)
	if !slices.Equal(before, after) {
		t.Fatalf("tree under %s changed:\nbefore: %v\nafter:  %v", dir, before, after)
	}
}

// makeWritable restores owner write permission recursively, never following a
// symlink, so a failed assertion with read-only fixture directories still lets
// t.TempDir clean up. It works through an os.Root confined to dir.
func makeWritable(dir string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	makeWritableAt(root, ".")
}

func makeWritableAt(root *os.Root, name string) {
	info, err := root.Lstat(name)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		return
	}
	if info.IsDir() {
		_ = root.Chmod(name, info.Mode().Perm()|0o700)
	} else {
		_ = root.Chmod(name, info.Mode().Perm()|0o600)
	}
	if !info.IsDir() {
		return
	}
	dir, err := root.Open(name)
	if err != nil {
		return
	}
	entries, err := dir.ReadDir(-1)
	_ = dir.Close()
	if err != nil {
		return
	}
	for _, entry := range entries {
		makeWritableAt(root, filepath.Join(name, entry.Name()))
	}
}
