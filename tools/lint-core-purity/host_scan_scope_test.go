package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfiguredScanDirectories(t *testing.T) {
	for _, scan := range []struct {
		name  string
		dir   string
		mode  string
		scope string
	}{
		{"shared", "internal/cli", modeReport, scopeHardGate},
		{"extraction", "pkg/c2", modeReport, scopeFullHost},
		{"host-tests", "internal", modeHostTestReport, scopeHardGate},
	} {
		t.Run(scan.name, func(t *testing.T) {
			for _, state := range []string{"missing", "empty", "present"} {
				t.Run(state, func(t *testing.T) {
					root := t.TempDir()
					writeTempGoFile(t, root, "go.mod", "module fixture\n")
					writeTempGoFile(t, root, "core/nested/clean_test.go", "package fixture\n")
					scope := "core\n"
					switch scan.name {
					case "shared":
						// This entry is excluded from the AST gate, so only the loader can check it.
						scope += scan.dir + "\n"
					case "extraction":
						writeTempGoFile(t, root, "internal/cli/clean.go", "package fixture\n")
					}
					writeScopeFixture(t, root, scope)
					switch state {
					case "empty":
						writeTempGoFile(t, root, scan.dir+"/vendor/ignored_test.go", "package fixture\n")
						if scan.mode == modeHostTestReport {
							writeTempGoFile(t, root, scan.dir+"/production.go", "package fixture\n")
						}
					case "present":
						writeTempGoFile(t, root, scan.dir+"/nested/clean_test.go", "package fixture\n")
					}

					t.Chdir(root)
					var stdout, stderr bytes.Buffer
					code := runCLI(&stdout, &stderr, cliOptions{
						mode: scan.mode, scope: scan.scope, format: formatText, commit: "fixture",
					})
					t.Logf("exit %d, stderr %q", code, stderr.String())
					if state == "present" {
						if code != 0 {
							t.Fatalf("existing source should pass, got exit %d", code)
						}
						return
					}
					if code != 2 || !strings.Contains(stderr.String(), scan.dir) {
						t.Fatalf("want exit 2 naming %s, got exit %d with stderr %q", scan.dir, code, stderr.String())
					}
				})
			}
		})
	}
}

// These tests pin the SHARED host-scan scope (tools/lint-core-purity/host-scan-dirs.txt),
// the ONE list both the import guard and the AST guard read. They cover the
// enumeration itself ("is the scope right?") — distinct from the discrimination
// tests, which only show the guard fires on whatever it happens to enumerate.
//
// See docs/architecture/guard-scope-inventory.md: a green guard whose scope is
// a hand-maintained list can silently look at less than its name claims.

const hostScanScopeRel = "host-scan-dirs.txt"

func hostScanScopePath(t *testing.T) string {
	t.Helper()
	return filepath.Join(repoRoot(t), "tools", "lint-core-purity", hostScanScopeRel)
}

// mustLoadHostScanDirs loads the shared host-scan scope for root or fails the
// test. Tests that need the raw shared list (before astGateExcludedDirs) use it.
func mustLoadHostScanDirs(t *testing.T, root string) []string {
	t.Helper()
	shared, err := loadHostScanDirs(root)
	if err != nil {
		t.Fatalf("loadHostScanDirs(%s) = %v, want nil", root, err)
	}
	return shared
}

// hardGateDirsForTest returns the effective AST-gate scope (the shared list
// minus the AST gate's explicit exclusions) for the real checkout, by loading
// the shared authority the same way production runCLI does. Tests use this
// instead of a package global so production and test paths cannot diverge.
func hardGateDirsForTest(t *testing.T) []string {
	t.Helper()
	shared, err := loadHostScanDirs(repoRoot(t))
	if err != nil {
		t.Fatalf("loadHostScanDirs(repo root) = %v, want nil", err)
	}
	return astScanDirs(shared)
}

// hardGateScanDirsForTest is the scanDir form of hardGateDirsForTest.
func hardGateScanDirsForTest(t *testing.T) []scanDir {
	t.Helper()
	shared, err := loadHostScanDirs(repoRoot(t))
	if err != nil {
		t.Fatalf("loadHostScanDirs(repo root) = %v, want nil", err)
	}
	return scanDirsFrom(scopeHardGate, shared)
}

// readHostScanScope parses the shared file the same way loadHostScanDirs does.
func readHostScanScope(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path) // #nosec G304 -- path is a committed scope file or a test fixture under t.TempDir.
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	var dirs []string
	for _, line := range strings.Split(string(data), "\n") {
		if i := strings.IndexByte(line, '#'); i >= 0 {
			line = line[:i]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		dirs = append(dirs, line)
	}
	return dirs
}

func writeScopeFixture(t *testing.T, root, body string) {
	t.Helper()
	dir := filepath.Join(root, "tools", "lint-core-purity")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir scope dir: %v", err)
	}
	// #nosec G703 -- test helper: dir is rooted at a t.TempDir(); the name is a fixed constant.
	if err := os.WriteFile(filepath.Join(dir, hostScanScopeRel), []byte(body), 0o644); err != nil {
		t.Fatalf("write scope fixture: %v", err)
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// TestHostScanScope_LoadsAndCoversEveryExistingDir proves the committed scope
// is non-empty, every entry exists on disk, and the loader accepts it.
func TestHostScanScope_LoadsAndCoversEveryExistingDir(t *testing.T) {
	root := repoRoot(t)
	dirs := readHostScanScope(t, hostScanScopePath(t))
	if len(dirs) == 0 {
		t.Fatal("shared host-scan scope is empty")
	}
	for _, dir := range dirs {
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(dir)))
		if err != nil || !info.IsDir() {
			t.Fatalf("shared host-scan scope lists %q but it is not a directory under %s", dir, root)
		}
	}
	if _, err := loadHostScanDirs(root); err != nil {
		t.Fatalf("loadHostScanDirs(real scope) = %v, want nil", err)
	}
}

// TestHostScanScope_NewDirIsScanned is the COVERAGE regression arm: a host dir
// added to the shared source must be walked (and a violation planted in it must
// be caught). Without deriving the scope, this is the case that stays green
// while the new dir is never scanned.
func TestHostScanScope_NewDirIsScanned(t *testing.T) {
	root := t.TempDir()
	const newDir = "internal/newlyadded"
	writeTempGoFile(t, root, newDir+"/imports.go", `package newlyadded

import _ "wefthq.dev/weft/sdlc-contract"
`)
	writeScopeFixture(t, root, "# only the new dir\n"+newDir+"\n")

	shared, err := loadHostScanDirs(root)
	if err != nil {
		t.Fatalf("loadHostScanDirs(new-dir scope) = %v, want nil", err)
	}
	if !contains(shared, newDir) {
		t.Fatalf("loader dropped %q declared in the shared scope", newDir)
	}
	if !contains(astScanDirs(shared), newDir) {
		t.Fatalf("AST gate does not scan %q added to the shared scope; a new dir must be walked", newDir)
	}
	violations, err := scanDirectories(root, scanDirsFrom(scopeHardGate, shared), newAllowlistIndex(), true)
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if !hasViolationInFile(root, violations, newDir+"/imports.go", "forbidden-sdlc-contract-import") {
		t.Fatalf("planted sdlc-contract import in %s was not caught: %+v", newDir, violations)
	}
}

// TestHostScanScope_FailsClosedWhenMissing proves the loader refuses a missing file.
func TestHostScanScope_FailsClosedWhenMissing(t *testing.T) {
	_, err := loadHostScanDirs(t.TempDir())
	if err == nil {
		t.Fatal("loadHostScanDirs(empty repo root) = nil, want an error (a missing scope must not yield an empty scan)")
	}
	if !strings.Contains(err.Error(), "read shared host-scan scope") {
		t.Fatalf("missing-scope error does not name the cause: %v", err)
	}
}

// TestHostScanScope_FailsClosedWhenEmpty proves an empty/comment-only file is refused.
func TestHostScanScope_FailsClosedWhenEmpty(t *testing.T) {
	root := t.TempDir()
	writeScopeFixture(t, root, "# only comments\n\n")
	_, err := loadHostScanDirs(root)
	if err == nil {
		t.Fatal("loadHostScanDirs(comment-only scope) = nil, want an error")
	}
	if !strings.Contains(err.Error(), "declares no directory") {
		t.Fatalf("empty-scope error does not name the cause: %v", err)
	}
}

// TestHostScanScope_FailsClosedWhenNoDirExists proves a non-empty list whose
// entries all miss the disk is refused rather than scanned as zero.
func TestHostScanScope_FailsClosedWhenNoDirExists(t *testing.T) {
	root := t.TempDir()
	writeScopeFixture(t, root, "internal/does-not-exist\n")
	_, err := loadHostScanDirs(root)
	if err == nil {
		t.Fatal("loadHostScanDirs(nonexistent dirs) = nil, want an error")
	}
	if !strings.Contains(err.Error(), "internal/does-not-exist") {
		t.Fatalf("missing entry error does not name the directory: %v", err)
	}
}

// TestAstGateExclusion_IsExplicitAndReasoned pins the per-guard exclusion: every
// excluded dir must still be listed in the shared scope (so it is not hidden from
// BOTH guards) and must actually be dropped from the AST scope.
func TestAstGateExclusion_IsExplicitAndReasoned(t *testing.T) {
	root := repoRoot(t)
	shared, err := loadHostScanDirs(root)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	ast := astScanDirs(shared)
	if len(astGateExcludedDirs) == 0 {
		t.Fatal("astGateExcludedDirs is empty; internal/cli's cloud vocabulary must be explicitly excluded, not silently dropped")
	}
	for _, excluded := range astGateExcludedDirs {
		if !contains(shared, excluded) {
			t.Fatalf("excluded dir %q is not in the shared scope; it would be invisible to BOTH guards", excluded)
		}
		if contains(ast, excluded) {
			t.Fatalf("excluded dir %q is still in the AST scan scope", excluded)
		}
	}
}
