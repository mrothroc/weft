package e2eutil

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/testutil/sourcefiles"
)

func TestHeadBinaryRefusesOverride(t *testing.T) {
	const probe = "WEFT_TEST_HEAD_BINARY_REFUSAL"
	if os.Getenv(probe) == "1" {
		(&LocalWorkerEnv{}).StartWorker(t)
		t.Fatal("refusal probe unexpectedly continued")
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), executable, "-test.run=^TestHeadBinaryRefusesOverride$")
	override := filepath.Join(t.TempDir(), "override")
	cmd.Env = SetEnv(SetEnv(os.Environ(), probe, "1"), "WEFT_CAPSTONE_BINARY", override)
	out, err := cmd.CombinedOutput()
	exit, ok := err.(*exec.ExitError)
	if !ok || exit.ExitCode() != 1 ||
		!strings.Contains(string(out), "LocalWorkerEnv.StartWorker: test-built binary") ||
		!strings.Contains(string(out), override) {
		t.Fatalf("expected named binary refusal with exit 1, got %v\n%s", err, out)
	}
	t.Logf("child diagnosed the mismatching binary:\n%s", out)
}

func TestE2EHostSelectionUsesOwners(t *testing.T) {
	violations, err := unguardedHostSelections(t, filepath.Join(FindRepoRoot(), "test", "e2e"))
	if err != nil {
		t.Fatal(err)
	}
	for _, violation := range violations {
		t.Error(violation)
	}
}

func TestE2EHostSelectionDetectsNewHelper(t *testing.T) {
	root := t.TempDir()
	gitfixture.Run(t, root, "init", "--template=", "-q")
	dir := filepath.Join(root, "newpackage")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	source := `package newpackage
import (
	"os/exec"
	harness "wefthq.dev/weft/test/e2e/internal/e2eutil"
)
func newWorkerHelper() error {
	binary := harness.BinaryPath
	return exec.Command(binary, "worker", "start").Run()
}
`
	if err := os.WriteFile(filepath.Join(dir, "worker_test.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	violations, err := unguardedHostSelections(t, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(violations) != 1 || !strings.Contains(violations[0], "worker_test.go:7") ||
		!strings.Contains(violations[0], "newWorkerHelper") {
		t.Fatalf("expected rejection naming the new helper, got %v", violations)
	}
	t.Log(violations[0])
}

func TestE2EHostSelectionIgnoresGitIgnoredScratch(t *testing.T) {
	root := t.TempDir()
	gitfixture.Run(t, root, "init", "--template=", "-q")
	write := func(name, source string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const source = `package fixture
import harness "wefthq.dev/weft/test/e2e/internal/e2eutil"
func readHost() string { return harness.BinaryPath }
`
	write(".gitignore", "scratch/\n")
	write("scratch/wip.go", "package fixture\n\nfunc broken( {\n")
	write("scratch/host.go", source)
	write("tracked.go", source)
	gitfixture.Run(t, root, "add", "--", "tracked.go")
	write("untracked.go", source)

	violations, err := unguardedHostSelections(t, root)
	if err != nil {
		t.Fatalf("guard should skip gitignored scratch without a parse error: %v", err)
	}
	want := []string{
		"tracked.go:3: readHost reads BinaryPath directly; use an explicit binary or HeadBinary",
		"untracked.go:3: readHost reads BinaryPath directly; use an explicit binary or HeadBinary",
	}
	if !slices.Equal(violations, want) {
		t.Fatalf("violations = %q, want only the tracked and untracked violations %q", violations, want)
	}
}

// Check access to the default itself. Following individual exec call shapes
// would miss a copy through a local variable, struct, or another helper.
func unguardedHostSelections(t testing.TB, root string) ([]string, error) {
	t.Helper()
	var violations []string
	fset := token.NewFileSet()
	for _, name := range sourcefiles.Go(t, root) {
		rel := filepath.FromSlash(name)
		file, err := parser.ParseFile(fset, filepath.Join(root, rel), nil, parser.SkipObjectResolution)
		if err != nil {
			return violations, err
		}
		utility := filepath.Dir(rel) == filepath.Join("internal", "e2eutil")
		alias := ""
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return violations, err
			}
			if importPath == "wefthq.dev/weft/test/e2e/internal/e2eutil" {
				alias = "e2eutil"
				if spec.Name != nil {
					alias = spec.Name.Name
				}
			}
		}
		for _, decl := range file.Decls {
			name := "package initializer"
			if function, ok := decl.(*ast.FuncDecl); ok {
				name = function.Name.Name
			}
			if utility && ownsDefaultHost(filepath.Base(rel), decl) {
				continue
			}
			ast.PreorderStack(decl, nil, func(node ast.Node, parents []ast.Node) bool {
				switch reference := node.(type) {
				case *ast.SelectorExpr:
					if receiver, ok := reference.X.(*ast.Ident); ok && receiver.Name == alias &&
						reference.Sel.Name == "BinaryPath" {
						violations = append(violations, hostSelectionViolation(fset, rel, reference.Pos(), name))
					}
				case *ast.Ident:
					if (utility || alias == ".") && reference.Name == "BinaryPath" {
						// A selector's field is qualified, not a bare reference.
						if len(parents) > 0 {
							if selector, ok := parents[len(parents)-1].(*ast.SelectorExpr); ok && selector.Sel == reference {
								return true
							}
						}
						violations = append(violations, hostSelectionViolation(fset, rel, reference.Pos(), name))
					}
				}
				return true
			})
		}
	}
	return violations, nil
}

func hostSelectionViolation(fset *token.FileSet, path string, pos token.Pos, name string) string {
	return fmt.Sprintf("%s:%d: %s reads BinaryPath directly; use an explicit binary or HeadBinary", path, fset.Position(pos).Line, name)
}

func ownsDefaultHost(file string, decl ast.Decl) bool {
	function, ok := decl.(*ast.FuncDecl)
	if !ok {
		variable, ok := decl.(*ast.GenDecl)
		if !ok || file != "main.go" || variable.Tok != token.VAR || len(variable.Specs) != 1 {
			return false
		}
		spec := variable.Specs[0].(*ast.ValueSpec)
		return len(spec.Names) == 1 && spec.Names[0].Name == "BinaryPath" && len(spec.Values) == 0
	}
	name := function.Name.Name
	switch file {
	case "main.go":
		return name == "runWorkerTests" || name == "HeadBinary" || name == "selectedBinary"
	case "cli_env_test.go":
		return name == "testMustRunCLIFailure"
	case "mcp_lifecycle_test.go":
		return name == "TestMCPLaunchInputsMatchEntryPoints" || name == "TestStartMCPSessionLifecycleReapsChild"
	default:
		return false
	}
}
