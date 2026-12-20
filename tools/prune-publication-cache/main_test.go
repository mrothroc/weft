package main

import (
	"bytes"
	"os"
	"path/filepath"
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
	t.Run("cache path has no parent", func(t *testing.T) {
		code, _, errOut := runTool(t, "-cache-path=weft-publication")
		if code != 2 || !strings.Contains(errOut, "no publication root") {
			t.Fatalf("exit=%d stderr=%s, want exit 2 naming the missing parent", code, errOut)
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
