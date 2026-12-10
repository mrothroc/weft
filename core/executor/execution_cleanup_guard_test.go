package executor

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"strings"
	"testing"
)

// Only direct syntax in the named entry points is covered; computed commands
// and arbitrary data flow are outside these consolidation guards' reach.
// Corpus arguments let negative controls exercise the same checks without runtime configuration.
func cleanupSource(t *testing.T, corpus fs.FS, path string) string {
	t.Helper()
	data, err := fs.ReadFile(corpus, path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
func cleanupFunction(t *testing.T, corpus fs.FS, path, name string) string {
	t.Helper()
	source := cleanupSource(t, corpus, path)
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, path, source, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == name {
			return source[fs.Position(fn.Pos()).Offset:fs.Position(fn.End()).Offset]
		}
	}
	t.Fatalf("missing guarded function %s:%s", path, name)
	return ""
}
func TestExecutionFixturesUseSharedGitSetup(t *testing.T) {
	checkTestExecutionFixturesUseSharedGitSetup(t, os.DirFS(".."))
}

func checkTestExecutionFixturesUseSharedGitSetup(t *testing.T, corpus fs.FS) {
	t.Helper()
	for _, tc := range []struct{ path, init, run string }{
		{"executor/workspace_worktree_characterization_test.go", "worktreeCharacterizationRepo", "worktreeCharacterizationGit"},
	} {
		if body := cleanupFunction(t, corpus, tc.path, tc.init); !strings.Contains(body, "gitfixture.Init(") || strings.Contains(body, `"init"`) {
			t.Errorf("%s: repository setup must delegate to gitfixture.Init", tc.path)
		}
		if body := cleanupFunction(t, corpus, tc.path, tc.run); !strings.Contains(body, "gitfixture.Run(") || strings.Contains(body, "exec.Command") {
			t.Errorf("%s: Git driver must delegate to gitfixture.Run", tc.path)
		}
	}
}

func TestManagedWorkspaceInspectionEntryPointsDelegate(t *testing.T) {
	checkTestManagedWorkspaceInspectionEntryPointsDelegate(t, os.DirFS(".."))
}

func checkTestManagedWorkspaceInspectionEntryPointsDelegate(t *testing.T, corpus fs.FS) {
	t.Helper()
	for _, tc := range []struct{ path, name string }{
		{"executor/workspace_readiness.go", "ValidateWorkspaceReadiness"},
		{"executor/workspace_invocation.go", "ResolveManagedWorkspaceGit"},
	} {
		body := cleanupFunction(t, corpus, tc.path, tc.name)
		if !strings.Contains(body, "inspectManagedWorkspace(") || strings.Contains(body, "managedGitRead(") {
			t.Errorf("%s must delegate managed inspection", tc.name)
		}
	}
	paths, err := fs.Glob(corpus, "executor/*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range paths {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := fs.ReadFile(corpus, name)
		if err != nil {
			t.Fatal(err)
		}
		source := string(data)
		privateDirectory := strings.Contains(source, `"--absolute-git-dir"`)
		checkoutSnapshot := strings.Contains(source, `"--git-common-dir"`) && strings.Contains(source, `"--show-toplevel"`)
		if (privateDirectory || checkoutSnapshot) && path.Base(name) != "workspace_inspection.go" {
			t.Errorf("second private Git-directory inspector in %s", path.Base(name))
		}
	}
}
func TestWorkspaceResultEvidenceCallersDelegate(t *testing.T) {
	checkTestWorkspaceResultEvidenceCallersDelegate(t, os.DirFS(".."))
}

func checkTestWorkspaceResultEvidenceCallersDelegate(t *testing.T, corpus fs.FS) {
	t.Helper()
	for _, tc := range []struct{ path, name string }{
		{"executor/workspace_result.go", "CaptureWorkspaceResult"},
		{"executor/workspace_gate_snapshot.go", "CaptureWorkspaceGateSnapshot"},
		{"executor/run_finalizer.go", "prepare"},
	} {
		if !strings.Contains(cleanupFunction(t, corpus, tc.path, tc.name), "captureWorkspaceResultEvidence(") {
			t.Errorf("%s must delegate result evidence capture", tc.name)
		}
	}
	body := cleanupFunction(t, corpus, "executor/event_terminal.go", "withPreparedRunEvent")
	if strings.Contains(body, "ManagedIdentity") || strings.Contains(body, "WorkspaceResultRef{") {
		t.Error("event decorator reconstructs result evidence")
	}
}

func TestFailureDiagnosticsUseTypedFinalization(t *testing.T) {
	checkTestFailureDiagnosticsUseTypedFinalization(t, os.DirFS(".."))
}

func checkTestFailureDiagnosticsUseTypedFinalization(t *testing.T, corpus fs.FS) {
	t.Helper()
	for _, dir := range []string{"executor", "worker"} {
		paths, err := fs.Glob(corpus, path.Join(dir, "*.go"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("guard corpus %s: %v", dir, err)
		}
		for _, name := range paths {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			source, err := fs.ReadFile(corpus, name)
			if err != nil {
				t.Fatal(err)
			}
			file, err := parser.ParseFile(token.NewFileSet(), name, source, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(file, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && (id.Name == "WithFailureDiagnostic" || id.Name == "FailureDiagnosticFromContext" || id.Name == "failureDiagnosticKey") {
					t.Errorf("diagnostic context tunnel in %s", path.Base(name))
				}
				if lit, ok := n.(*ast.BasicLit); ok && (lit.Value == `"failure_message"` || lit.Value == `"failure_message_truncated"`) {
					t.Errorf("diagnostic metadata tunnel in %s", path.Base(name))
				}
				return true
			})
		}
	}
}

func TestManagedWorkspaceInspectorLockScope(t *testing.T) {
	checkTestManagedWorkspaceInspectorLockScope(t, os.DirFS(".."))
}

func checkTestManagedWorkspaceInspectorLockScope(t *testing.T, corpus fs.FS) {
	t.Helper()
	// The runtime boundary test checks the actual OS lock; this direct-body guard
	// additionally pins one acquisition and lexical release in the inspector.
	body := cleanupFunction(t, corpus, "executor/workspace_inspection.go", "inspectManagedWorkspace")
	if strings.Count(body, "lockWorktreeCommonDirectory(") != 1 || !strings.Contains(body, "defer unlock()") {
		t.Error("inspector must release its single common-directory lock before returning")
	}
	for _, call := range []string{".Execute(", ".Progress(", ".Finalize(", ".emit(", "PrepareState("} {
		if strings.Contains(body, call) {
			t.Errorf("external callback inside inspector lock scope: %s", call)
		}
	}
}

func TestCoreGitFixtureHasNoApplicationImports(t *testing.T) {
	checkTestCoreGitFixtureHasNoApplicationImports(t, os.DirFS(".."))
}

func checkTestCoreGitFixtureHasNoApplicationImports(t *testing.T, corpus fs.FS) {
	t.Helper()
	for _, path := range []string{"testutil/gitfixture/repository.go", "testutil/gitfixture/snapshot.go"} {
		source := cleanupSource(t, corpus, path)
		file, err := parser.ParseFile(token.NewFileSet(), path, source, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, dep := range file.Imports {
			if strings.Contains(dep.Path.Value, "wefthq.dev/") {
				t.Errorf("neutral Git fixture imports application code: %s", dep.Path.Value)
			}
		}
	}
}
