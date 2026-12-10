package scripts

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// This package's only non-test artifact is the shell guard
// internal/scripts/lint-core-purity-imports. These arms prove that guard
// DISCRIMINATES: each one copies the real script into a hermetic t.TempDir()
// fixture repo at <tmp>/internal/scripts/<script>, so the script's own
// "dirname(BASH_SOURCE)/../.." repository-root anchor resolves to the fixture
// and never to the live checkout. Every fixture derives its module path from
// its OWN go.mod, so no arm depends on the live module spelling.

const purityGuardScript = "lint-core-purity-imports"

const purityOKMessage = "core-purity imports OK"

// purityGuardRun is one invocation's captured result.
type purityGuardRun struct {
	stdout string
	stderr string
	rc     int
}

// purityFixture creates a fixture repository root containing a byte-for-byte
// copy of the real guard at internal/scripts/. The caller writes go.mod and
// fixture .go files.
func purityFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	scriptDst := filepath.Join(root, "internal", "scripts", purityGuardScript)
	if err := os.MkdirAll(filepath.Dir(scriptDst), 0o755); err != nil {
		t.Fatalf("mkdir fixture script dir: %v", err)
	}
	// The test's working directory is internal/scripts (the package dir), so
	// the guard is readable by its bare name.
	src, err := os.ReadFile(purityGuardScript)
	if err != nil {
		t.Fatalf("read %s (test cwd must be internal/scripts): %v", purityGuardScript, err)
	}
	if err := os.WriteFile(scriptDst, src, 0o755); err != nil { // #nosec G703 -- destination is under the fixture's own t.TempDir; the copy must stay executable.
		t.Fatalf("write fixture guard copy: %v", err)
	}
	// The guard derives its Boundary B/C host dirs from the shared scope file
	// tools/lint-core-purity/host-scan-dirs.txt; a fixture stands in for a real
	// checkout, so give it the file. A missing scope is fail-closed, which
	// arms 15-17 assert.
	purityWriteScope(t, root, "internal/app\n")
	return root
}

// purityWriteScope writes the shared host-scan scope a fixture's guard reads.
func purityWriteScope(t *testing.T, root, body string) {
	t.Helper()
	purityWriteFile(t, root, "tools/lint-core-purity/host-scan-dirs.txt", body)
}

// purityWriteFile writes rel beneath root, creating parent directories.
func purityWriteFile(t *testing.T, root, rel, content string) {
	t.Helper()
	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", rel, err)
	}
}

// purityRunGuard runs the fixture's guard copy with its cwd set to
// filepath.Join(root, cwdRel). cwdRel "" means the fixture root.
func purityRunGuard(t *testing.T, root, cwdRel string) purityGuardRun {
	t.Helper()
	cmd := exec.Command("bash", filepath.Join(root, "internal", "scripts", purityGuardScript))
	cmd.Dir = filepath.Join(root, cwdRel)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	runErr := cmd.Run()
	rc := 0
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			t.Fatalf("run guard: %v", runErr)
		}
		rc = exitErr.ExitCode()
	}
	return purityGuardRun{stdout: stdout.String(), stderr: stderr.String(), rc: rc}
}

// assertPurityArm asserts the exit code and every required message substring
// on the chosen stream.
func assertPurityArm(t *testing.T, name string, got purityGuardRun, wantRC int, messageOnStderr bool, wantMessages ...string) {
	t.Helper()
	if got.rc != wantRC {
		t.Fatalf("%s: exit = %d, want %d\nstdout:\n%s\nstderr:\n%s", name, got.rc, wantRC, got.stdout, got.stderr)
	}
	haystack, stream := got.stdout, "stdout"
	if messageOnStderr {
		haystack, stream = got.stderr, "stderr"
	}
	for _, wantMessage := range wantMessages {
		if !strings.Contains(haystack, wantMessage) {
			t.Fatalf("%s: %s does not contain %q\nstdout:\n%s\nstderr:\n%s", name, stream, wantMessage, got.stdout, got.stderr)
		}
	}
}

// purityHostFile is a production (non-test) host file importing importPath.
func purityHostFile(importPath string) string {
	return "package app\n\nimport (\n\t_ \"" + importPath + "\"\n)\n"
}

// writeModuleGoMod writes a minimal go.mod declaring modulePath.
func writeModuleGoMod(t *testing.T, root, modulePath string) {
	t.Helper()
	purityWriteFile(t, root, "go.mod", "module "+modulePath+"\n\ngo 1.24.0\n")
}

// TestPurityGuard_Arms drives every required discrimination arm against the
// fixture-copied real script.
func TestPurityGuard_Arms(t *testing.T) {
	t.Run("arm1_plugin_import_in_host_production_file_is_refused", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		purityWriteFile(t, root, "internal/app/x.go", purityHostFile("wefthq.dev/weft/plugins/foo"))
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 1", got, 1, true, "internal/app/x.go", "generic host code depends on plugins/")
	})

	t.Run("arm2_sdlc_contract_import_in_host_production_file_is_refused", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		purityWriteFile(t, root, "internal/app/x.go", purityHostFile("wefthq.dev/weft/sdlc-contract/software"))
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 2", got, 1, true, "internal/app/x.go", "generic host code imports the SDLC contract")
	})

	t.Run("arm3_clean_fixture_passes", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		purityWriteFile(t, root, "internal/app/x.go", "package app\n")
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 3", got, 0, false, purityOKMessage)
	})

	t.Run("arm4_missing_go_mod_fails_closed", func(t *testing.T) {
		root := purityFixture(t)
		purityWriteFile(t, root, "internal/app/x.go", "package app\n")
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 4", got, 2, true, "go.mod")
	})

	t.Run("arm5_go_mod_without_module_line_fails_closed", func(t *testing.T) {
		root := purityFixture(t)
		purityWriteFile(t, root, "go.mod", "go 1.24.0\n")
		purityWriteFile(t, root, "internal/app/x.go", "package app\n")
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 5", got, 2, true, "go.mod")
	})

	t.Run("arm6_subdirectory_invocation_keeps_verdicts", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		purityWriteFile(t, root, "internal/app/x.go", purityHostFile("wefthq.dev/weft/plugins/foo"))
		violating := purityRunGuard(t, root, "internal/app")
		assertPurityArm(t, "arm 6 (violating)", violating, 1, true, "internal/app/x.go", "generic host code depends on plugins/")

		clean := purityFixture(t)
		writeModuleGoMod(t, clean, "wefthq.dev/weft")
		purityWriteFile(t, clean, "internal/app/x.go", "package app\n")
		passing := purityRunGuard(t, clean, "internal/app")
		assertPurityArm(t, "arm 6 (clean)", passing, 0, false, purityOKMessage)
	})

	t.Run("arm7_module_path_is_derived_not_hard_coded", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "example.com/other")
		purityWriteFile(t, root, "internal/app/x.go", purityHostFile("example.com/other/plugins/x"))
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 7", got, 1, true, "internal/app/x.go", "generic host code depends on plugins/")
	})

	t.Run("arm8_comment_only_mention_is_not_a_violation", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		purityWriteFile(t, root, "internal/app/x.go", "package app\n\n// see wefthq.dev/weft/plugins/foo for background\n")
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 8", got, 0, false, purityOKMessage)
	})

	t.Run("arm9_deleted_internal_gate_import_is_refused", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		// Built by concatenation on purpose: Boundary A of the real guard scans
		// EVERY .go file in the repository (test files included), so a contiguous
		// literal here would be reported as a violation of the guard under test.
		deletedGateImport := "wefthq.dev/weft" + "/internal/gate"
		purityWriteFile(t, root, "internal/app/x.go", purityHostFile(deletedGateImport))
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 9", got, 1, true, "internal/app/x.go", "internal/gate imports detected")
	})

	// Arms 10-12 pin that each boundary matches its own package path, not a
	// prefix of it and not some other module import on the same line.
	t.Run("arm10_allowed_import_beside_a_plugin_mention_passes", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		purityWriteFile(t, root, "internal/app/x.go",
			"package app\n\nimport (\n\t_ \"wefthq.dev/weft/core/process\" // not wefthq.dev/weft/plugins/foo\n)\n")
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 10", got, 0, false, purityOKMessage)
	})

	t.Run("arm11_package_sharing_the_gate_prefix_passes", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		purityWriteFile(t, root, "internal/app/x.go", purityHostFile("wefthq.dev/weft/internal/gateway"))
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 11", got, 0, false, purityOKMessage)
	})

	t.Run("arm12_package_sharing_the_sdlc_contract_prefix_passes", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		purityWriteFile(t, root, "internal/app/x.go", purityHostFile("wefthq.dev/weft/sdlc-contractor/x"))
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 12", got, 0, false, purityOKMessage)
	})

	t.Run("arm13_sdlc_contract_module_root_import_is_refused", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		purityWriteFile(t, root, "internal/app/x.go", purityHostFile("wefthq.dev/weft/sdlc-contract"))
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 13", got, 1, true, "internal/app/x.go", "generic host code imports the SDLC contract")
	})

	t.Run("arm14_crlf_go_mod_still_derives_the_module_path", func(t *testing.T) {
		root := purityFixture(t)
		purityWriteFile(t, root, "go.mod", "module wefthq.dev/weft\r\n\r\ngo 1.24.0\r\n")
		purityWriteFile(t, root, "internal/app/x.go", purityHostFile("wefthq.dev/weft/plugins/foo"))
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 14", got, 1, true, "internal/app/x.go", "generic host code depends on plugins/")
	})

	// Arms 15-18 pin the SHARED host-scan scope: the guard reads ONE list
	// (tools/lint-core-purity/host-scan-dirs.txt) instead of a hand-maintained
	// shell array, and fails closed when that list is missing or degenerate.
	t.Run("arm15_new_dir_added_to_the_shared_scope_is_scanned", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		// The scope names a dir the old hardcoded list never had, with a
		// violation inside it. If the guard scanned a fixed list this would
		// pass clean; deriving the scope finds the import.
		purityWriteScope(t, root, "internal/newlyadded\n")
		purityWriteFile(t, root, "internal/newlyadded/y.go", purityHostFile("wefthq.dev/weft/plugins/foo"))
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 15", got, 1, true, "internal/newlyadded/y.go", "generic host code depends on plugins/")
	})

	t.Run("arm16_missing_shared_scope_fails_closed", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		if err := os.Remove(filepath.Join(root, "tools", "lint-core-purity", "host-scan-dirs.txt")); err != nil {
			t.Fatalf("remove scope: %v", err)
		}
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 16", got, 2, true, "shared host-scan scope", "cannot derive the Boundary B/C host directories")
	})

	t.Run("arm17_empty_shared_scope_fails_closed", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		purityWriteScope(t, root, "# only comments\n\n")
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 17", got, 2, true, "declares no directory", "refusing to scan an empty scope")
	})

	t.Run("arm18_shared_scope_only_dirs_exist_is_scanned", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		// A scope entry that does not exist on disk must be skipped (not red),
		// and its clean in-repo sibling still scanned: the comment-only lines
		// and stray entries do not empty the scope.
		purityWriteScope(t, root, "internal/app\ninternal/does-not-exist\n")
		purityWriteFile(t, root, "internal/app/x.go", "package app\n")
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 18", got, 0, false, purityOKMessage)
	})

	t.Run("arm19_scope_with_no_existing_dir_fails_closed", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		// Every entry is absent on disk: the scope resolves to nothing, which
		// must refuse rather than run find with no paths and pass.
		purityWriteScope(t, root, "internal/does-not-exist\ninternal/also-missing\n")
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 19", got, 2, true, "none exist under", "refusing to scan a scope that resolves to nothing")
	})

	t.Run("arm20_final_scope_line_without_newline_is_read", func(t *testing.T) {
		root := purityFixture(t)
		writeModuleGoMod(t, root, "wefthq.dev/weft")
		// The only entry has no trailing newline; it must still be read
		// rather than dropped (which would refuse the scope as empty).
		purityWriteScope(t, root, "internal/app")
		purityWriteFile(t, root, "internal/app/x.go", "package app\n")
		got := purityRunGuard(t, root, "")
		assertPurityArm(t, "arm 20", got, 0, false, purityOKMessage)
	})
}
