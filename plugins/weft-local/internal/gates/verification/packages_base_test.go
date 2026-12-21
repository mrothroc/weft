package verification

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

func selectionGit(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", args...)
	cmd.Dir = root
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func selectionCommit(t *testing.T, root string) string {
	t.Helper()
	selectionGit(t, root, "add", ".")
	selectionGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=", "commit", "-qm", "fixture change")
	return selectionGit(t, root, "rev-parse", "HEAD")
}

func selectionRepo(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module example.invalid/selection\n\ngo 1.24.0\n")
	writeFile(t, filepath.Join(root, ".gitignore"), "ignored/\n")
	for _, pkg := range []string{"changed", "other"} {
		writeFile(t, filepath.Join(root, pkg, "code.go"), "package "+pkg+"\n")
		writeFile(t, filepath.Join(root, pkg, "code_test.go"), "package "+pkg+"\nimport \"testing\"\nfunc TestSelection(t *testing.T) {}\n")
	}
	selectionGit(t, root, "init", "-q")
	return root, selectionCommit(t, root)
}

func selectionFailingTest(t *testing.T, root, pkg, name string) {
	t.Helper()
	writeFile(t, filepath.Join(root, pkg, name), "package "+pkg+"\nimport \"testing\"\nfunc TestSelection(t *testing.T) { t.Fatal(\"dirty-selection-marker\") }\n")
}

func TestBuildTestGateDirtyWork(t *testing.T) {
	t.Setenv("GOWORK", "off")
	for _, state := range []string{"unstaged", "staged", "untracked", "committed_and_dirty"} {
		t.Run(state, func(t *testing.T) {
			root, base := selectionRepo(t)
			target := "./changed"
			switch state {
			case "untracked":
				// Remove the tracked test's declaration so the new test is unique.
				writeFile(t, filepath.Join(root, "changed", "code_test.go"), "package changed\n")
				base = selectionCommit(t, root)
				selectionFailingTest(t, root, "changed", "new_test.go")
			case "committed_and_dirty":
				writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Changed = true\n")
				selectionCommit(t, root)
				selectionFailingTest(t, root, "other", "code_test.go")
				target = "./changed ./other"
			default:
				selectionFailingTest(t, root, "changed", "code_test.go")
				if state == "staged" {
					selectionGit(t, root, "add", ".")
				}
			}
			findings, err := (&BuildTestGate{}).Check(t.Context(), VerificationInput{Root: root, BaseCommit: base})
			if err != nil {
				t.Fatal(err)
			}
			if len(findings) != 1 || !strings.Contains(findings[0].Message, "go test -timeout=4m30s -count=1 -v "+target+"` failed") || !strings.Contains(findings[0].Message, "dirty-selection-marker") {
				t.Fatalf("dirty work was not tested with targets %q: %+v", target, findings)
			}
		})
	}
}

func TestChangedGoPackagesAgainstBase(t *testing.T) {
	for _, state := range []string{"committed", "docs_only", "root", "deleted_file", "deleted_directory", "rename", "nul_paths", "ignored"} {
		t.Run(state, func(t *testing.T) {
			root, base := selectionRepo(t)
			want := []string{"./changed"}
			switch state {
			case "committed":
				writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst New = true\n")
				selectionCommit(t, root)
			case "docs_only":
				writeFile(t, filepath.Join(root, "README.md"), "docs\n")
				want = []string{}
			case "root":
				writeFile(t, filepath.Join(root, "root.go"), "package root\n")
				want = []string{"."}
			case "deleted_file":
				if err := os.Remove(filepath.Join(root, "changed", "code_test.go")); err != nil {
					t.Fatal(err)
				}
			case "deleted_directory":
				if err := os.RemoveAll(filepath.Join(root, "changed")); err != nil {
					t.Fatal(err)
				}
				want = []string{"./..."}
			case "rename":
				selectionGit(t, root, "mv", "changed/code.go", "other/moved.go")
				want = []string{"./changed", "./other"}
			case "nul_paths":
				if runtime.GOOS == "windows" {
					t.Skip("Windows filenames cannot contain newlines")
				}
				for _, dir := range []string{" leading", "line\nbreak"} {
					writeFile(t, filepath.Join(root, dir, "code.go"), "package fixture\n")
				}
				want = []string{"./ leading", "./line\nbreak"}
			case "ignored":
				writeFile(t, filepath.Join(root, "ignored", "code.go"), "package ignored\n")
				want = []string{}
			}
			got, err := changedGoPackages(t.Context(), root, base)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("selection=%q, want %q", got, want)
			}
		})
	}
}

func TestBuildTestGateSelectionFailureRunsFullSuite(t *testing.T) {
	t.Setenv("GOWORK", "off")
	for _, failure := range []string{"blank", "moving_ref", "option", "unknown_base", "diff", "untracked"} {
		t.Run(failure, func(t *testing.T) {
			root, base := selectionRepo(t)
			selectionFailingTest(t, root, "changed", "code_test.go")
			selectionCommit(t, root)
			switch failure {
			case "blank":
				base = " \t"
			case "moving_ref":
				base = "HEAD"
			case "option":
				base = "--quiet"
			case "unknown_base":
				base = strings.Repeat("f", 40)
			default:
				if runtime.GOOS == "windows" {
					t.Skip("PATH-based shell Git fixture requires POSIX")
				}
				realGit, err := exec.LookPath("git")
				if err != nil {
					t.Fatal(err)
				}
				dir := t.TempDir()
				t.Setenv("SELECTION_REAL_GIT", realGit)
				command := "diff"
				if failure == "untracked" {
					command = "ls-files"
				}
				t.Setenv("SELECTION_FAIL_COMMAND", command)
				writeFile(t, filepath.Join(dir, "git"), `#!/bin/sh
if [ "$1" = "$SELECTION_FAIL_COMMAND" ]; then exit 1; fi
exec "$SELECTION_REAL_GIT" "$@"
`)
				t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			}
			findings, err := (&BuildTestGate{}).Check(t.Context(), VerificationInput{Root: root, BaseCommit: base})
			if err != nil {
				t.Fatal(err)
			}
			if failure == "unknown_base" {
				if len(findings) != 2 || findings[1].Severity != "INFO" || !strings.Contains(findings[1].Message, "could not be completed") {
					t.Fatalf("unknown pinned base must report an incomplete comparison: %+v", findings)
				}
				findings = findings[:1]
			}
			if len(findings) != 1 || !strings.Contains(findings[0].Message, "go test -timeout=19m0s -count=1 -v ./...` failed") || !strings.Contains(findings[0].Message, "dirty-selection-marker") {
				t.Fatalf("selection failure %s skipped failing full-suite tests: %+v", failure, findings)
			}
		})
	}
}
