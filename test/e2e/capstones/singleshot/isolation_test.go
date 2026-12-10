//go:build darwin || linux

package singleshot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// assertIsolatedEnv proves the child environment points every product write root
// at the test temp tree: HOME, WEFT_HOME and WEFT_RUNTIME_DIR must all resolve
// under it. This is the redirection premise the rest of the isolation proof
// rests on — if the binary is told to write under the test tree, it cannot
// target the operator's runtime.
// The invoking operator's home is unreachable here: TestRunnerIsolatesTestProcessHome
// guards RunTests' runtimeenv isolation.
func (f *singleShotFixture) assertIsolatedEnv(t assertionReporter) {
	t.Helper()
	prefixes := testTreePrefixes(t)
	env := map[string]string{}
	for _, entry := range f.env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			env[key] = value
		}
	}
	for _, key := range []string{"HOME", "WEFT_HOME", "WEFT_RUNTIME_DIR"} {
		value, ok := env[key]
		if !ok || value == "" {
			t.Fatalf("fixture environment does not set %s", key)
		}
		inside := false
		for _, prefix := range prefixes {
			if pathWithin(value, prefix) {
				inside = true
				break
			}
		}
		if !inside {
			t.Fatalf("fixture %s=%q is outside the test temp root %v", key, value, prefixes)
		}
	}
	if env["WEFT_HOME"] != filepath.Join(f.home, ".weft") {
		t.Fatalf("fixture WEFT_HOME=%q, want %q", env["WEFT_HOME"], filepath.Join(f.home, ".weft"))
	}
	if env["WEFT_RUNTIME_DIR"] != f.runtime {
		t.Fatalf("fixture WEFT_RUNTIME_DIR=%q, want %q", env["WEFT_RUNTIME_DIR"], f.runtime)
	}
}

// assertEngineHome proves the engine subprocess itself observed the isolated
// HOME, measured from the process the product launched rather than the parent.
func (f *singleShotFixture) assertEngineHome(t *testing.T) {
	t.Helper()
	lines := f.engineWitness(t, "home")
	if len(lines) == 0 {
		t.Fatal("engine HOME observation is empty")
	}
	for _, got := range lines {
		if got != f.home {
			t.Errorf("engine observed HOME=%q want %q", got, f.home)
		}
	}
}

// assertProductWritesUnderTestHome is the redirection positive control: after a
// real run, the product's OWN writes must exist under the test tree — the
// materialized bundled-plugin cache under the test HOME, and the provisioned
// runtime workspaces under WEFT_RUNTIME_DIR. A green "nothing touched the real
// home" claim is vacuous unless the binary is observed writing somewhere, so
// this pins where it wrote.
func (f *singleShotFixture) assertProductWritesUnderTestHome(t assertionReporter) {
	t.Helper()
	// The test sets the cache base to $HOME/.weft/cache, so the host writes
	// bundled content in its v2 sibling under that same test HOME.
	cacheRoot := filepath.Join(f.home, ".weft", "cache-v2")
	matches, err := filepath.Glob(filepath.Join(cacheRoot, "weft-local", "*", "plugin.yaml"))
	if err != nil {
		t.Fatalf("scanning v2 bundled cache: %v", err)
	}
	if len(matches) == 0 {
		t.Fatalf("product materialized no bundled-plugin cache under the test HOME %s", cacheRoot)
	}
	binary := filepath.Join(filepath.Dir(matches[0]), "bin", "weft-local")
	info, err := os.Stat(binary)
	if err != nil || info.Size() == 0 {
		t.Fatalf("product cache under the test HOME has no runtime binary: %v", err)
	}
	// The runtime root must carry the provisioned workspace the run executed in.
	workspaces := filepath.Join(f.runtime, "workspaces")
	entries, err := os.ReadDir(workspaces)
	if err != nil || len(entries) == 0 {
		t.Fatalf("product created no workspace under the test runtime %s: %v", workspaces, err)
	}
	// Every write root must still be inside the test temp tree.
	prefixes := testTreePrefixes(t)
	for _, root := range []string{cacheRoot, f.runtime} {
		inside := false
		for _, prefix := range prefixes {
			if pathWithin(root, prefix) {
				inside = true
				break
			}
		}
		if !inside {
			t.Fatalf("product write root %s escaped the test temp tree %v", root, prefixes)
		}
	}
	// The invoking operator's home is unreachable here: TestRunnerIsolatesTestProcessHome
	// guards RunTests' runtimeenv isolation.
}

// testTreePrefixes returns the prefixes that identify the test temp tree, in both
// the raw and symlink-resolved forms. On macOS os.TempDir() is /var/folders/...
// (with a trailing separator) while the kernel reports /private/var/folders/...,
// and the product canonicalizes the paths it prints, so a single-form prefix check
// produces a false failure. Prefixes are cleaned so appending a separator cannot
// create a doubled one.
func testTreePrefixes(t assertionReporter) []string {
	t.Helper()
	temp := os.TempDir()
	prefixes := []string{filepath.Clean(temp)}
	if resolved, err := filepath.EvalSymlinks(temp); err == nil {
		if clean := filepath.Clean(resolved); clean != prefixes[0] {
			prefixes = append(prefixes, clean)
		}
	}
	return prefixes
}

// assertRunPathsUnderTestTree proves by redirection that every absolute path the
// run printed resolves inside the test temp tree — the provisioned workspace and
// the repository the result names. With HOME, WEFT_HOME and WEFT_RUNTIME_DIR all
// redirected there, an operator-runtime path cannot appear, so a green result
// cannot come from the run having quietly used the real ~/.weft.
func (f *singleShotFixture) assertRunPathsUnderTestTree(t assertionReporter, out string) {
	t.Helper()
	prefixes := testTreePrefixes(t)
	seen := 0
	for _, line := range parseWire(out) {
		for _, key := range []string{"workspace", "repository"} {
			value, ok := line.fields[key]
			if !ok || value == "" {
				continue
			}
			if !filepath.IsAbs(value) {
				continue
			}
			inside := false
			for _, prefix := range prefixes {
				if pathWithin(value, prefix) {
					inside = true
					break
				}
			}
			if !inside {
				t.Errorf("run output %s=%q escapes the test temp tree %v", key, value, prefixes)
				continue
			}
			seen++
		}
	}
	if seen == 0 {
		t.Errorf("%s", "run output named no absolute workspace/repository path to check")
	}
}

// pathWithin is the package's sole containment predicate. Clean both sides
// before checking equality or a separator boundary; lexical prefixes alone
// accept traversal and sibling names. Callers supply raw and resolved roots
// where symlink aliases matter, without walking the operator's .weft directory.
func pathWithin(path, root string) bool {
	path, root = filepath.Clean(path), filepath.Clean(root)
	if !filepath.IsAbs(path) || !filepath.IsAbs(root) {
		return false
	}
	return path == root || strings.HasPrefix(path, strings.TrimSuffix(root, string(os.PathSeparator))+string(os.PathSeparator))
}

// TestSingleShotIsolation proves AC5: the operator's checkout is untouched, the
// run executes in a provisioned checkout, and every write lands under the
// fixture's own HOME/.weft and project .weft. Isolation is proven by REDIRECTION —
// every product write root resolves into the test tree and the product's writes
// are observed there. The invoking operator's home is unreachable here:
// TestRunnerIsolatesTestProcessHome guards RunTests' runtimeenv isolation.
func TestSingleShotIsolation(t *testing.T) {
	t.Run("witness_helpers", testSingleShotWitnessHelpers)
	t.Run("cli", testSingleShotIsolationCLI)
}

func testSingleShotIsolationCLI(t *testing.T) {
	censusPositiveControl(t)
	first := newSingleShotFixture(t, "commit")
	// Positive control: the checkout-untouched comparison must detect a real
	// dirty operator checkout, or the green assertion below is vacuous.
	first.touchSourceMutation(t)
	first.assertIsolatedEnv(t)
	if status := singleShotGit(t, first.root, "status", "--porcelain"); status != "" {
		t.Fatalf("scenario checkout is not clean at start: %q", status)
	}

	template := templateRepo(t)
	beforeTemplate := treeStamp(t, template)
	binaryInfo, err := os.Stat(first.binary)
	if err != nil {
		t.Fatalf("shared binary: %v", err)
	}
	binaryBefore := binaryInfo.ModTime()

	// A second scenario built from the same template must reuse the same binary
	// path and the same template directory, proving the fixtures share one build
	// and one copy source rather than rebuilding or re-cloning.
	second := newSingleShotFixture(t, "commit")
	if second.root == first.root {
		t.Fatal("scenarios share a checkout root")
	}
	if filepath.Dir(second.root) != filepath.Dir(first.root) {
		t.Errorf("scenario roots are not sibling temp dirs: %s vs %s", second.root, first.root)
	}
	if second.binary != first.binary {
		t.Fatalf("scenarios selected different binaries: %q and %q", first.binary, second.binary)
	}
	afterBinary, err := os.Stat(second.binary)
	if err != nil {
		t.Fatal(err)
	}
	if !afterBinary.ModTime().Equal(binaryBefore) {
		t.Errorf("shared binary was rebuilt between scenarios: %s -> %s", binaryBefore, afterBinary.ModTime())
	}

	// Re-point the bundled-plugin cache at $HOME/.weft/cache so the product's own
	// cache materialization is a write UNDER THE TEST HOME, which the redirection
	// positive control below then observes.
	first.env = singleShotEnv(first.env, "WEFT_BUNDLED_PLUGIN_CACHE="+filepath.Join(first.home, ".weft", "cache"))
	first.assertIsolatedEnv(t)

	out, stderr, code := first.observedDispatch(t, "isolation")
	if code != 0 {
		t.Fatalf("isolation dispatch exit=%d:\n%s\n%s", code, out, stderr)
	}
	assertTerminal(t, out, "completed", 0)
	first.assertProvisionedWorkspace(t, first.engineRoots(t))
	first.assertEngineHome(t)
	first.assertSourceUntouched(t)
	if second.repoBefore != second.snapshotSource(t) {
		t.Errorf("untouched sibling scenario changed")
	}

	// Redirection proof: the product wrote under the test HOME/runtime and no
	// printed absolute path escapes the test tree.
	first.assertProductWritesUnderTestHome(t)
	first.assertRunPathsUnderTestTree(t, out)
	// The invoking operator's home is unreachable here: TestRunnerIsolatesTestProcessHome
	// guards RunTests' runtimeenv isolation.

	if diff := stampDiff(beforeTemplate, treeStamp(t, template)); len(diff) != 0 {
		t.Errorf("shared template repository changed during the run: %v", diff)
	}
	// No scenario-local copy of the host binary: the run used the shared build.
	for _, root := range []string{first.root, second.root} {
		if _, err := os.Stat(filepath.Join(root, "weft")); !os.IsNotExist(err) {
			t.Errorf("scenario %s contains a rebuilt host binary: %v", root, err)
		}
	}
}
