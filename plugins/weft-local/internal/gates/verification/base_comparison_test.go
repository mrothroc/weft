package verification

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
	"wefthq.dev/weft/plugins/weft-local/internal/review"
)

const baseComparisonModule = "example.invalid/base-comparison"

func baseComparisonRepo(t *testing.T, tests string) string {
	t.Helper()
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOFLAGS", "")
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module "+baseComparisonModule+"\n\ngo 1.24.0\n")
	writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\n")
	writeFile(t, filepath.Join(root, "changed", "code_test.go"), "package changed\nimport \"testing\"\n"+tests)
	selectionGit(t, root, "init", "-q")
	return root
}

func baseComparisonSharedFailure(t *testing.T) (root, base string) {
	t.Helper()
	root = baseComparisonRepo(t, `func TestShared(t *testing.T) {
	t.Run("child", func(t *testing.T) { t.Fatal("shared failure") })
}
`)
	base = selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Candidate = true\n")
	return root, base
}

func evaluateBaseComparison(t *testing.T, root, base string) Evaluation {
	t.Helper()
	got, err := (&BuildTestGate{}).Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
	if err != nil {
		t.Fatalf("Evaluate() error = %v", err)
	}
	return got
}

func requireComparisonFinding(t *testing.T, f review.Finding, severity, category, action string, parts ...string) {
	t.Helper()
	if f.Severity != severity || f.Category != category || (action != "" && f.ActionClass != action) {
		t.Fatalf("finding = %+v, want %s/%s/%s", f, severity, category, action)
	}
	for _, part := range parts {
		if !strings.Contains(f.Message, part) {
			t.Errorf("finding message %q does not contain %q", f.Message, part)
		}
	}
}

func requireSharedBaseComparison(t *testing.T, got Evaluation, base string) {
	t.Helper()
	if got.Blocked || got.DegradedSummary == "" || got.CheckSucceeded || len(got.Evidence) != 0 || len(got.Findings) != 1 || got.Findings[0].ActionClass != "" {
		t.Fatalf("Evaluate() = %+v, want one finding routed by severity", got)
	}
	requireComparisonFinding(t, got.Findings[0], "INFO", "environment", "",
		base, "go test -timeout", "-v", baseComparisonModule+"/changed", "TestShared/child", "Verification degraded")
}

func TestVerificationBaseComparisonSharedFailureDegrades(t *testing.T) {
	root, base := baseComparisonSharedFailure(t)
	requireSharedBaseComparison(t, evaluateBaseComparison(t, root, base), base)
}

func TestVerificationBaseComparisonRootPackageSharedFailureDegrades(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOFLAGS", "")
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "go.mod"), "module "+baseComparisonModule+"\n\ngo 1.24.0\n")
	writeFile(t, filepath.Join(root, "code.go"), "package fixture\n")
	writeFile(t, filepath.Join(root, "code_test.go"), `package fixture
import "testing"
func TestShared(t *testing.T) { t.Fatal("shared root package failure") }
`)
	selectionGit(t, root, "init", "-q")
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "code.go"), "package fixture\nconst Candidate = true\n")

	got := evaluateBaseComparison(t, root, base)
	if got.Blocked || got.DegradedSummary == "" || got.CheckSucceeded || len(got.Evidence) != 0 || len(got.Findings) != 1 || got.Findings[0].ActionClass != "" {
		t.Fatalf("Evaluate() = %+v, want one finding routed by severity", got)
	}
	requireComparisonFinding(t, got.Findings[0], "INFO", "environment", "",
		base, "go test -timeout=4m30s -count=1 -v "+baseComparisonModule, baseComparisonModule+" TestShared", "Verification degraded")
}

func TestVerificationBaseComparisonNewFailureStaysChangeFailure(t *testing.T) {
	root := baseComparisonRepo(t, `func TestNew(t *testing.T) {}`+"\n")
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "changed", "code_test.go"), `package changed
import "testing"
func TestNew(t *testing.T) { t.Fatal("candidate diagnostic") }
`)
	got := evaluateBaseComparison(t, root, base)
	if len(got.Findings) != 1 {
		t.Fatalf("Evaluate() findings = %+v, want only the change failure", got.Findings)
	}
	requireComparisonFinding(t, got.Findings[0], "CRITICAL", "correctness", "AUTO_FIX",
		"go test -timeout=4m30s -count=1 -v ./changed", "candidate diagnostic")
}

func TestVerificationBaseComparisonMixed(t *testing.T) {
	root, base := baseComparisonSharedFailure(t)
	writeFile(t, filepath.Join(root, "changed", "new_test.go"), `package changed
import "testing"
func TestNew(t *testing.T) { t.Fatal("candidate diagnostic") }
`)
	got := evaluateBaseComparison(t, root, base)
	if len(got.Findings) != 1 || strings.Contains(got.Findings[0].Message, "shared failure") || strings.Contains(got.Findings[0].Message, "TestShared") {
		t.Fatalf("want only the new failure, got %+v", got)
	}
	if d := got.RejectionDiagnostic(); d != "test failed in "+baseComparisonModule+"/changed TestNew" {
		t.Fatalf("want only the new failure in diagnostic, got %q", d)
	}
	requireComparisonFinding(t, got.Findings[0], "CRITICAL", "correctness", "AUTO_FIX", "TestNew", "candidate diagnostic")
}

func TestVerificationBaseComparisonChangedAssertion(t *testing.T) {
	root, base := baseComparisonSharedFailure(t)
	writeFile(t, filepath.Join(root, "changed", "code_test.go"), `package changed
import "testing"
func TestShared(t *testing.T) {
    t.Run("child", func(t *testing.T) { t.Fatal("changed assertion") })
}
`)
	got := evaluateBaseComparison(t, root, base)
	if len(got.Findings) != 1 {
		t.Fatalf("unexpected findings %+v", got)
	}
	requireComparisonFinding(t, got.Findings[0], "CRITICAL", "correctness", "AUTO_FIX", "TestShared/child", "changed assertion")
}

func TestVerificationBaseComparisonNewPackage(t *testing.T) {
	root := baseComparisonRepo(t, "func TestPass(t *testing.T) {}\n")
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "added", "code.go"), "package added\n")
	// A missing package also gives a Go test [setup failed] line at the base.
	// The same summary for an existing package with a broken test import is new.
	writeFile(t, filepath.Join(root, "added", "code_test.go"), `package added
import _ "example.invalid/nonexistent-dependency"
`)
	got := evaluateBaseComparison(t, root, base)
	if len(got.Findings) != 1 {
		t.Fatalf("Evaluate() findings = %+v, want only the change failure", got.Findings)
	}
	requireComparisonFinding(t, got.Findings[0], "CRITICAL", "correctness", "AUTO_FIX",
		baseComparisonModule+"/added", "[setup failed]")
}

func TestVerificationBaseComparisonOnlyFailingPackagesRerun(t *testing.T) {
	root := baseComparisonRepo(t, `func TestShared(t *testing.T) {
	t.Run("child", func(t *testing.T) { t.Fatal("shared failure") })
}
`)
	marker := filepath.Join(t.TempDir(), "passing-package-ran-at-base")
	t.Setenv("FIXTURE_BASE_COMPARISON_MARKER", marker)
	writeFile(t, filepath.Join(root, "passing", "code.go"), "package passing\n")
	writeFile(t, filepath.Join(root, "passing", "code_test.go"), `package passing
import (
	"os"
	"testing"
)
func TestPassing(t *testing.T) {
	if _, err := os.Stat("../candidate-only"); os.IsNotExist(err) {
		if err := os.WriteFile(os.Getenv("FIXTURE_BASE_COMPARISON_MARKER"), []byte("ran"), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
`)
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "candidate-only"), "candidate\n")
	for _, pkg := range []string{"changed", "passing"} {
		writeFile(t, filepath.Join(root, pkg, "code.go"), "package "+pkg+"\nconst Candidate = true\n")
	}
	requireSharedBaseComparison(t, evaluateBaseComparison(t, root, base), base)
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("passing package ran on the base or marker could not be checked: %v", err)
	}
}

func TestVerificationBaseComparisonUnmaterializableBaseFailsClosed(t *testing.T) {
	root, _ := baseComparisonSharedFailure(t)
	base := strings.Repeat("f", 40)
	got := evaluateBaseComparison(t, root, base)
	if len(got.Findings) != 2 {
		t.Fatalf("Evaluate() findings = %+v, want change failure and comparison error", got.Findings)
	}
	requireComparisonFinding(t, got.Findings[0], "CRITICAL", "correctness", "AUTO_FIX", "shared failure")
	requireComparisonFinding(t, got.Findings[1], "INFO", "environment", "", base, "could not be completed", "checkout")
}

func TestVerificationBaseComparisonTimeoutFailsClosed(t *testing.T) {
	root, base := baseComparisonSharedFailure(t)
	expired := make(chan struct{})
	close(expired)
	var budget time.Duration
	g := &BuildTestGate{testRunner: func(ctx context.Context, spec execproc.Spec) execproc.Result {
		if spec.Dir != root {
			budget = spec.Timeout
			spec.TimeoutSource = func(time.Duration) <-chan struct{} { return expired }
		}
		return execproc.Run(ctx, spec)
	}}
	got, err := g.Evaluate(t.Context(), VerificationInput{Root: root, BaseCommit: base})
	if err != nil || len(got.Findings) != 2 {
		t.Fatalf("Evaluate() = %+v, %v, want change failure and comparison timeout", got, err)
	}
	if !got.Blocked || got.CheckSucceeded || !strings.Contains(got.BlockReason(), "Base test command timed out after 5m0s") || !strings.Contains(got.BlockReason(), "go test -timeout=4m30s -count=1 -v") {
		t.Fatalf("lost base timeout: %+v", got)
	}
	if budget != scaleTimeout(1) {
		t.Errorf("base test timeout = %s, want %s", budget, scaleTimeout(1))
	}
	requireComparisonFinding(t, got.Findings[0], "CRITICAL", "correctness", "AUTO_FIX", "shared failure")
	requireComparisonFinding(t, got.Findings[1], "INFO", "environment", "", base, "could not be completed", "timed out")
}

func TestVerificationBaseComparisonLeavesNoRefsOrWorktrees(t *testing.T) {
	root := baseComparisonRepo(t, `func TestShared(t *testing.T) {
	t.Run("child", func(t *testing.T) { t.Fatal("shared failure") })
}
`)
	common := selectionGit(t, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	witness := filepath.Join(t.TempDir(), "source-worktrees-during-test")
	t.Setenv("FIXTURE_SOURCE_GIT_DIR", common)
	t.Setenv("FIXTURE_WORKTREE_WITNESS", witness)
	writeFile(t, filepath.Join(root, "changed", "source_git_test.go"), `package changed
import ("fmt"; "os"; "path/filepath"; "testing")
func TestObserveSourceGit(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(os.Getenv("FIXTURE_SOURCE_GIT_DIR"), "worktrees"))
	if err != nil && !os.IsNotExist(err) { t.Fatal(err) }
	if err := os.WriteFile(os.Getenv("FIXTURE_WORKTREE_WITNESS"), []byte(fmt.Sprint(len(entries))), 0600); err != nil { t.Fatal(err) }
}
`)
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Candidate = true\n")
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)
	refs := func() string {
		return selectionGit(t, root, "for-each-ref", "--format=%(refname) %(objectname)")
	}
	worktrees := func() string { return selectionGit(t, root, "worktree", "list", "--porcelain") }
	beforeRefs, beforeWorktrees := refs(), worktrees()
	beforeGitDir := baseComparisonGitMetadata(t, common)
	got := evaluateBaseComparison(t, root, base)
	if after := refs(); after != beforeRefs {
		t.Errorf("refs changed\nbefore:\n%s\nafter:\n%s", beforeRefs, after)
	}
	if after := worktrees(); after != beforeWorktrees {
		t.Errorf("worktrees changed\nbefore:\n%s\nafter:\n%s", beforeWorktrees, after)
	}
	if after := baseComparisonGitMetadata(t, common); !reflect.DeepEqual(after, beforeGitDir) {
		t.Errorf("source Git metadata changed\nbefore: %v\nafter: %v", beforeGitDir, after)
	}
	if data, err := os.ReadFile(witness); err != nil || string(data) != "0" {
		t.Errorf("source worktree count observed during base test = %q, %v, want 0", data, err)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "verification-base-") {
			t.Errorf("temporary base material remains: %s", entry.Name())
		}
	}
	requireSharedBaseComparison(t, got, base)
}

func baseComparisonGitMetadata(t *testing.T, common string) map[string]string {
	t.Helper()
	metadata := make(map[string]string)
	entries, err := os.ReadDir(common)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		metadata[entry.Name()] = ""
	}
	gitDir := os.DirFS(common)
	for _, path := range []string{"refs", "worktrees", "packed-refs"} {
		if err := fs.WalkDir(gitDir, path, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				metadata[path] = ""
				return nil
			}
			data, err := fs.ReadFile(gitDir, path)
			metadata[path] = string(data)
			return err
		}); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
	return metadata
}

func TestVerificationBaseComparisonLinkedCheckoutWithUnreferencedBase(t *testing.T) {
	root, original := baseComparisonSharedFailure(t)
	tree := selectionGit(t, root, "rev-parse", original+"^{tree}")
	base := selectionGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit-tree", tree, "-m", "unreferenced base")
	if refs := selectionGit(t, root, "for-each-ref", "--contains", base); refs != "" {
		t.Fatalf("fixture base %s is already reachable from refs: %s", base, refs)
	}
	linked := filepath.Join(t.TempDir(), "candidate")
	selectionGit(t, root, "-c", "core.hooksPath="+os.DevNull, "worktree", "add", "-q", "--detach", linked, original)
	writeFile(t, filepath.Join(linked, "changed", "code.go"), "package changed\nconst Candidate = true\n")
	requireSharedBaseComparison(t, evaluateBaseComparison(t, linked, base), base)
}

func TestPrefixBaseRecheck(t *testing.T) {
	for _, drift := range []bool{false, true} {
		input, bin := prefixFixture(t, "pkg/change.go")
		prefixLauncher(t, bin, "go1.2.3", `if [ "$1" = list ]; then printf '{"ImportPath":"fixture/pkg","Dir":"%s/pkg"}\n' "$PWD"; fi`)
		calls := 0
		g := &BuildTestGate{testRunner: func(ctx context.Context, spec execproc.Spec) execproc.Result {
			calls++
			if spec.Timeout != 7*time.Second || !spec.ReplaceEnv || !slices.Contains(spec.Env, "PWD="+spec.Dir) || !slices.Contains(spec.Env, "GOCACHE=cache-sentinel") || spec.Binary != filepath.Join(bin, "go") {
				t.Fatal("base comparison lost the checked environment, launcher or timeout")
			}
			if calls == 2 && (spec.Dir == input.Root || !slices.Equal(spec.Args, []string{"test", "-count=1", "-timeout=6.3s", "-v", "fixture/pkg"})) {
				t.Fatalf("wrong base rerun %q", spec.Args)
			}
			if drift {
				prefixLauncher(t, bin, "go1.2.4", "exit 0")
			}
			return execproc.Result{Class: execproc.ExitError, ExitCode: 1, Err: errors.New("exit"), Stdout: "=== RUN   TestFixture\n    secret_test.go:1: cache-sentinel\n--- FAIL: TestFixture (0.00s)\nFAIL\tfixture/pkg\t0.01s\n", Stderr: "cache-sentinel"}
		}}
		ev, err := g.Evaluate(t.Context(), input)
		if err != nil || ev.CheckSucceeded || len(ev.Evidence) != 0 || len(ev.Findings) == 0 || strings.Count(prefixCalls(t, bin), "version\n") != 2 {
			t.Fatalf("base comparison: %+v %v %q", ev, err, prefixCalls(t, bin))
		}
		for _, f := range ev.Findings {
			if strings.Contains(f.Message, "cache-sentinel") {
				t.Fatal("comparison leaked output")
			}
		}
		if drift {
			if d := ev.RejectionDiagnostic(); d != "test failed" {
				t.Fatalf("qualified diagnostic exposed output: %q", d)
			}
			if calls != 1 || !isCorrectnessFailure(ev.Findings[0]) || len(ev.Findings) != 2 || !strings.Contains(ev.Findings[1].Message, "tool_version_mismatch: go") {
				t.Fatalf("lost candidate failure %+v", ev)
			}
		} else if calls != 2 || ev.Blocked || ev.DegradedSummary == "" || ev.Findings[0].Severity != "INFO" || ev.Findings[0].ActionClass != "" || ev.Findings[0].Category != "environment" {
			t.Fatalf("shared failure %+v", ev)
		}
	}
}

func TestVerificationBaseComparisonListsAllAffectedTests(t *testing.T) {
	var tests strings.Builder
	for i := range 25 {
		fmt.Fprintf(&tests, "func TestCase%02d(t *testing.T) { t.Fatal(\"known issue\") }\n", i)
	}
	root := baseComparisonRepo(t, tests.String()+"func TestBaseOnly(t *testing.T) { t.Fatal(\"removed\") }\n")
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "changed", "code_test.go"), "package changed\nimport \"testing\"\n"+tests.String())
	got := evaluateBaseComparison(t, root, base)
	if got.Blocked || len(got.Findings) != 1 || got.Findings[0].Severity != "INFO" || strings.Contains(got.DegradedSummary, "TestBaseOnly") {
		t.Fatalf("unexpected outcome %+v", got)
	}
	for i := range 25 {
		if !strings.Contains(got.Findings[0].Message, fmt.Sprintf("TestCase%02d", i)) {
			t.Fatalf("missing case %d: %s", i, got.Findings[0].Message)
		}
	}
}

func TestVerificationBaseComparisonResolvesTemporaryRoot(t *testing.T) {
	root := baseComparisonRepo(t, `import "os"
import "path/filepath"
func TestShared(t *testing.T) { t.Fatal("shared failure") }
func TestBaseWorkingDirectory(t *testing.T) {
	if _, err := os.Stat("../candidate-only"); os.IsNotExist(err) {
		wd, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		resolved, err := filepath.EvalSymlinks(wd)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(os.TempDir(), "base-working-directory"), []byte(wd+"\n"+resolved), 0600); err != nil {
			t.Fatal(err)
		}
	}
}
`)
	base := selectionCommit(t, root)
	writeFile(t, filepath.Join(root, "changed", "code.go"), "package changed\nconst Candidate = true\n")
	writeFile(t, filepath.Join(root, "candidate-only"), "candidate\n")

	real := filepath.Join(t.TempDir(), "resolved-tmp")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "linked-tmp")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", link)
	t.Setenv("TMP", link)
	t.Setenv("TEMP", link)

	evaluateBaseComparison(t, root, base)
	recorded, err := os.ReadFile(filepath.Join(link, "base-working-directory"))
	if err != nil {
		t.Fatalf("base rerun did not record its working directory: %v", err)
	}
	working, resolved, ok := strings.Cut(string(recorded), "\n")
	if !ok {
		t.Fatalf("base rerun did not record its working directory: %q", recorded)
	}
	if working != resolved {
		t.Fatalf("base rerun used unresolved working directory %q (resolved %q)", working, resolved)
	}
}
