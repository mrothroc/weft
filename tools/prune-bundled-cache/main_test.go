package main

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/plugin"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

const testMarkerName = ".weft-materialized.json"

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

// isolateCache points HOME and the bundled cache at fresh temp dirs so no test
// can resolve to the operator's real ~/.weft, and clears the runtime-directory
// override so the cache override is the only root that can win.
func isolateCache(t *testing.T) string {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	base := filepath.Join(t.TempDir(), "cache")
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", base)
	t.Setenv("WEFT_RUNTIME_DIR", "")
	root := base + "-v2"
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

// writeFakeHost writes an executable /bin/sh script standing in for an installed
// host binary. Running it with `plugin list` materializes one cache entry per
// supplied "<plugin>/<entry>" into the probe cache directory.
func writeFakeHost(t *testing.T, entries ...string) string {
	t.Helper()
	return writeFakeHostForGeneration(t, "", entries...)
}

func writeFakeHostForGeneration(t *testing.T, suffix string, entries ...string) string {
	t.Helper()
	var body strings.Builder
	body.WriteString("#!/bin/sh\nset -eu\n")
	body.WriteString("cache_root=$WEFT_BUNDLED_PLUGIN_CACHE" + suffix + "\n")
	for _, entry := range entries {
		body.WriteString("/bin/mkdir -p \"$cache_root/" + entry + "\"\n")
		body.WriteString("printf '{}' > \"$cache_root/" + entry + "/" + testMarkerName + "\"\n")
	}
	body.WriteString("exit 0\n")
	path := filepath.Join(t.TempDir(), "weft")
	if err := os.WriteFile(path, []byte(body.String()), 0o755); err != nil {
		t.Fatalf("writing fake host binary: %v", err)
	}
	return path
}

// plantEntry creates a materialized cache entry under root.
func plantEntry(t *testing.T, root, rel string) string {
	t.Helper()
	dir := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("planting entry %s: %v", rel, err)
	}
	if err := os.WriteFile(filepath.Join(dir, testMarkerName), []byte("{}"), 0o644); err != nil {
		t.Fatalf("planting marker %s: %v", rel, err)
	}
	return dir
}

// snapshotTree records every path and its mode under root, so a test can assert
// that a dry run deleted nothing.
func snapshotTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		out[rel] = info.Mode().String()
		return nil
	})
	if err != nil {
		t.Fatalf("snapshotting %s: %v", root, err)
	}
	return out
}

func requireTreeUnchanged(t *testing.T, root string, before map[string]string) {
	t.Helper()
	after := snapshotTree(t, root)
	if len(after) != len(before) {
		t.Fatalf("tree changed: before has %d paths, after has %d", len(before), len(after))
	}
	for path, mode := range before {
		if after[path] != mode {
			t.Fatalf("tree changed at %q: before mode %q, after mode %q", path, mode, after[path])
		}
	}
}

func runTool(t *testing.T, args ...string) (rc int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	rc = run(args, &out, &errOut)
	return rc, out.String(), errOut.String()
}

// listedEntries returns the non-summary lines of stdout, in the order printed.
func listedEntries(t *testing.T, stdout string) []string {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
	if len(lines) == 1 && lines[0] == "" {
		return nil
	}
	return lines[:len(lines)-1]
}

// physicalPath resolves the /var -> /private/var temp-directory symlink so
// comparisons are against the same physical path the tool prints.
func physicalPath(t *testing.T, path string) string {
	t.Helper()
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		return resolved
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatalf("resolving %s: %v", path, err)
	}
	return absolute
}

func requireListed(t *testing.T, stdout string, want ...string) {
	t.Helper()
	got := listedEntries(t, stdout)
	for i := range got {
		got[i] = physicalPath(t, got[i])
	}
	sortedWant := make([]string, 0, len(want))
	for _, path := range want {
		sortedWant = append(sortedWant, physicalPath(t, path))
	}
	sort.Strings(sortedWant)
	if len(got) != len(sortedWant) {
		t.Fatalf("listed %v, want exactly %v", got, sortedWant)
	}
	for i := range sortedWant {
		if got[i] != sortedWant[i] {
			t.Fatalf("listed %v, want exactly %v", got, sortedWant)
		}
	}
}

func requireExists(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("expected %s to survive: %v", path, err)
	}
}

func requireGone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("expected %s to be deleted, Lstat err = %v", path, err)
	}
}

func TestDryRunListsOnlyUnreferencedAndDeletesNothing(t *testing.T) {
	root := isolateCache(t)
	referenced := plantEntry(t, root, "weft-local/0.1.0-referenced")
	staleLocal := plantEntry(t, root, "weft-local/0.1.0-stale")
	staleOther := plantEntry(t, root, "other-plugin/9.9.9-dead")
	inFlight := plantEntry(t, root, "weft-local/.tmp-extract-123")
	stray := filepath.Join(root, "stray.txt")
	if err := os.WriteFile(stray, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := writeFakeHost(t, "weft-local/0.1.0-referenced")

	before := snapshotTree(t, root)
	rc, stdout, stderr := runTool(t, "--host-binary", host)
	if rc != 0 {
		t.Fatalf("rc = %d, stderr = %s", rc, stderr)
	}
	requireListed(t, stdout, staleLocal, staleOther)
	if !strings.Contains(stdout, "dry run: 2 unreferenced entries (pass --apply to delete)") {
		t.Fatalf("missing dry-run summary in stdout:\n%s", stdout)
	}
	for _, kept := range []string{referenced, inFlight, stray} {
		if strings.Contains(stdout, kept) {
			t.Fatalf("dry run listed a kept path %s", kept)
		}
	}
	requireTreeUnchanged(t, root, before)
}

func TestApplyDeletesExactlyTheUnreferencedEntries(t *testing.T) {
	root := isolateCache(t)
	referenced := plantEntry(t, root, "weft-local/0.1.0-referenced")
	staleLocal := plantEntry(t, root, "weft-local/0.1.0-stale")
	staleOther := plantEntry(t, root, "other-plugin/9.9.9-dead")
	inFlight := plantEntry(t, root, "weft-local/.tmp-extract-123")
	stray := filepath.Join(root, "stray.txt")
	if err := os.WriteFile(stray, []byte("keep me"), 0o644); err != nil {
		t.Fatal(err)
	}
	host := writeFakeHost(t, "weft-local/0.1.0-referenced")

	rc, stdout, stderr := runTool(t, "--host-binary", host, "--apply")
	if rc != 0 {
		t.Fatalf("rc = %d, stderr = %s", rc, stderr)
	}
	if !strings.Contains(stdout, "deleted 2 entries") {
		t.Fatalf("missing apply summary in stdout:\n%s", stdout)
	}
	requireGone(t, staleLocal)
	requireGone(t, staleOther)
	for _, kept := range []string{referenced, inFlight, stray} {
		requireExists(t, kept)
	}
}

func TestCacheDirOutsideExpectedRootIsRefused(t *testing.T) {
	isolateCache(t)
	outside := t.TempDir()
	victim := plantEntry(t, outside, "weft-local/0.1.0-victim")
	host := writeFakeHost(t, "weft-local/0.1.0-referenced")

	rc, stdout, stderr := runTool(t, "--cache-dir", outside, "--host-binary", host, "--apply")
	if rc == 0 {
		t.Fatalf("expected refusal, rc = 0, stdout = %s", stdout)
	}
	if stderr == "" {
		t.Fatal("expected a refusal reason on stderr")
	}
	requireExists(t, victim)
}

func TestCacheDirSymlinkEscapeIsRefused(t *testing.T) {
	isolateCache(t)
	sibling := t.TempDir()
	victim := plantEntry(t, sibling, "weft-local/0.1.0-victim")
	link := filepath.Join(t.TempDir(), "cache-link")
	if err := os.Symlink(sibling, link); err != nil {
		t.Fatalf("creating symlink: %v", err)
	}
	host := writeFakeHost(t, "weft-local/0.1.0-referenced")

	rc, stdout, stderr := runTool(t, "--cache-dir", link, "--host-binary", host, "--apply")
	if rc == 0 {
		t.Fatalf("expected refusal, rc = 0, stdout = %s", stdout)
	}
	if stderr == "" {
		t.Fatal("expected a refusal reason on stderr")
	}
	requireExists(t, victim)
}

func TestProbeWithZeroEntriesIsAnError(t *testing.T) {
	root := isolateCache(t)
	stale := plantEntry(t, root, "weft-local/0.1.0-stale")
	host := writeFakeHost(t)

	rc, stdout, stderr := runTool(t, "--host-binary", host, "--apply")
	if rc == 0 {
		t.Fatalf("expected an error for a degenerate probe, rc = 0, stdout = %s", stdout)
	}
	if !strings.Contains(stderr, "no referenced entries") {
		t.Fatalf("stderr does not explain the degenerate probe:\n%s", stderr)
	}
	requireExists(t, stale)
}

func TestProbeThatExitsNonZeroIsAnError(t *testing.T) {
	root := isolateCache(t)
	stale := plantEntry(t, root, "weft-local/0.1.0-stale")
	host := filepath.Join(t.TempDir(), "weft")
	if err := os.WriteFile(host, []byte("#!/bin/sh\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	rc, stdout, stderr := runTool(t, "--host-binary", host, "--apply")
	if rc == 0 {
		t.Fatalf("expected an error for a failing probe, rc = 0, stdout = %s", stdout)
	}
	if !strings.Contains(stderr, "plugin list") {
		t.Fatalf("stderr does not name the failed probe:\n%s", stderr)
	}
	requireExists(t, stale)
}

func TestApplyRefusesEntriesOfALockedPlugin(t *testing.T) {
	root := isolateCache(t)
	stale := plantEntry(t, root, "weft-local/0.1.0-stale")
	host := writeFakeHost(t, "weft-local/0.1.0-referenced")

	held, err := plugin.TryWithBundledCacheLock(root, "weft-local", func() error {
		rc, stdout, stderr := runTool(t, "--host-binary", host, "--apply")
		if rc != 1 || !strings.Contains(stderr, "skipped (locked)") {
			t.Errorf("apply did not skip the held plugin: rc=%d stdout=%s stderr=%s", rc, stdout, stderr)
		}
		requireExists(t, stale)
		return nil
	})
	if err != nil || !held {
		t.Fatalf("could not hold plugin lock: held=%v err=%v", held, err)
	}
	rc, _, stderr := runTool(t, "--host-binary", host, "--apply")
	if rc != 0 {
		t.Fatalf("apply refused the unlocked persistent lock file: rc=%d stderr=%s", rc, stderr)
	}
	requireGone(t, stale)
	requireExists(t, filepath.Join(root, "weft-local.lock"))
}

func TestTwoHostBinariesKeepTheUnion(t *testing.T) {
	root := isolateCache(t)
	first := plantEntry(t, root, "weft-local/0.1.0-aaa")
	second := plantEntry(t, root, "weft-local/0.1.0-bbb")
	stale := plantEntry(t, root, "weft-local/0.1.0-ccc")
	hostA := writeFakeHost(t, "weft-local/0.1.0-aaa")
	hostB := writeFakeHostForGeneration(t, "-v2", "weft-local/0.1.0-bbb")

	rc, stdout, stderr := runTool(t, "--host-binary", hostA, "--host-binary", hostB)
	if rc != 0 {
		t.Fatalf("rc = %d, stderr = %s", rc, stderr)
	}
	requireListed(t, stdout, stale)

	rc, stdout, stderr = runTool(t, "--host-binary", hostA, "--host-binary", hostB, "--apply")
	if rc != 0 {
		t.Fatalf("apply rc = %d, stderr = %s", rc, stderr)
	}
	if !strings.Contains(stdout, "deleted 1 entries") {
		t.Fatalf("missing apply summary in stdout:\n%s", stdout)
	}
	requireExists(t, first)
	requireExists(t, second)
	requireGone(t, stale)
}

func TestDefaultsToHostBinariesOnPath(t *testing.T) {
	root := isolateCache(t)
	referenced := plantEntry(t, root, "weft-local/0.1.0-onpath")
	stale := plantEntry(t, root, "weft-local/0.1.0-stale")
	hostDir := t.TempDir()
	host := writeFakeHost(t, "weft-local/0.1.0-onpath")
	if err := os.Rename(host, filepath.Join(hostDir, "weft")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", hostDir)

	rc, stdout, stderr := runTool(t)
	if rc != 0 {
		t.Fatalf("rc = %d, stderr = %s", rc, stderr)
	}
	requireListed(t, stdout, stale)
	requireExists(t, referenced)
}

func TestMissingCacheRootIsNothingToPrune(t *testing.T) {
	root := isolateCache(t)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}

	rc, stdout, stderr := runTool(t)
	if rc != 0 {
		t.Fatalf("rc = %d, stderr = %s", rc, stderr)
	}
	if !strings.Contains(stdout, "nothing to prune") {
		t.Fatalf("missing nothing-to-prune message:\n%s", stdout)
	}
}

// relativeFakeHost returns the relative path (from the test's working directory)
// of a fake host binary inside a sibling "hostdir".
func relativeFakeHost(t *testing.T, entries ...string) string {
	t.Helper()
	parent := t.TempDir()
	hostDir := filepath.Join(parent, "hostdir")
	if err := os.MkdirAll(hostDir, 0o755); err != nil {
		t.Fatal(err)
	}
	host := writeFakeHost(t, entries...)
	if err := os.Rename(host, filepath.Join(hostDir, "weft")); err != nil {
		t.Fatal(err)
	}
	t.Chdir(parent)
	return "hostdir/weft"
}

func TestRelativeHostBinaryIsResolved(t *testing.T) {
	root := isolateCache(t)
	referenced := plantEntry(t, root, "weft-local/0.1.0-referenced")
	stale := plantEntry(t, root, "weft-local/0.1.0-stale")
	host := relativeFakeHost(t, "weft-local/0.1.0-referenced")

	rc, stdout, stderr := runTool(t, "--host-binary", host)
	if rc != 0 {
		t.Fatalf("relative --host-binary: rc = %d, stderr = %s", rc, stderr)
	}
	requireListed(t, stdout, stale)
	requireExists(t, referenced)
}

func TestRelativePathEntryIsResolved(t *testing.T) {
	root := isolateCache(t)
	referenced := plantEntry(t, root, "weft-local/0.1.0-referenced")
	stale := plantEntry(t, root, "weft-local/0.1.0-stale")
	relativeFakeHost(t, "weft-local/0.1.0-referenced")
	t.Setenv("PATH", "hostdir")

	rc, stdout, stderr := runTool(t)
	if rc != 0 {
		t.Fatalf("relative PATH entry: rc = %d, stderr = %s", rc, stderr)
	}
	requireListed(t, stdout, stale)
	requireExists(t, referenced)
}

func TestHelpExitsZero(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if rc := run([]string{"--help"}, &stdout, &stderr); rc != 0 {
		t.Fatalf("--help rc = %d, want 0; stderr = %s", rc, stderr.String())
	}
}
