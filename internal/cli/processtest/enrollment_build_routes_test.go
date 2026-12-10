//go:build unix

package processtest

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/cliartifact"
)

func testEnrollmentBuildRoutes(t *testing.T) {
	dir := cliartifact.RepositoryPath("internal/cli/processtest")
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := checkEnrollmentBuildRoutes(entry.Name(), raw); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, source, want string }{
		{"legacy", `import e "wefthq.dev/weft/internal/testutil/enrollmenttest"
func extra(t *testing.T) { e.BuildOverlay(t, nil) }`, "BuildOverlay"},
		{"fixed_owner_bypass", `import e "wefthq.dev/weft/internal/testutil/enrollmenttest"
var extra = e.BuildWALOverlay`, "BuildWALOverlay"},
		{"raw_compiler", `import a "wefthq.dev/weft/internal/testutil/cliartifact"
func extra(t *testing.T) { a.OwnedGoCommand(t, nil, "test", "-c", "./internal/cli").Run() }`, "OwnedGoCommand"},
		{"raw_exec", `import e "os/exec"
func extra() { e.Command("/private/go", "test", "-c", "./internal/cli").Run() }`, "Command"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := checkEnrollmentBuildRoutes("extra_test.go", []byte("package processtest\n"+tc.source))
			if err == nil || !strings.Contains(err.Error(), "extra build route "+tc.want) {
				t.Fatalf("source guard accepted extra route: %v", err)
			}
			t.Log(err)
		})
	}
}

const enrollmentFixtureImport = "wefthq.dev/weft/internal/testutil/enrollmenttest"
const cliArtifactImport = "wefthq.dev/weft/internal/testutil/cliartifact"

// Existing independent builds are confined to their current fixture owners.
var otherBuildRoutes = map[string][]string{
	"land_fixture_test.go:landCLIHost":                                      {"SharedHost"},
	"auth_exec_signal_test.go:TestAuthExecSignalEvidencePublication":        {"OwnedGoCommand", "RunFixtureCompile"},
	"auth_exec_integration_test.go:isolateExecutionCredentialBuild":         {"OwnedGoCommand"},
	"explicit_auth_fixture_test.go:isolateExecutionCredentialBuildExplicit": {"OwnedGoCommand"},
	"explicit_auth_fixture_test.go:buildExecutionCredentialBinaryExplicit":  {"BuildArtifactEnvironment"},
	"explicit_store_selection_test.go:TestExplicitStoreSelectionCLI":        {"OwnedGoCommand", "RunSharedCompile"},
	"host_binary_fixture_test.go:buildExecutionCredentialBinary":            {"OwnedGoCommand", "OwnedGoFactory"},
	"mcp_argv_process_test.go:TestMCPSyntaxBinaryExit":                      {"OwnedGoCommand", "RunSharedCompile"},
	"precedence_inversion_e2e_test.go:newPrecedenceFixture":                 {"OwnedGoCommand", "RunSharedCompile", "OwnedGoCommand", "RunSharedCompile"},
	"process_drain_fixture_build_test.go:buildProcessDrainStdioHelperAt":    {"SharedArtifact"},
	"worker_keychain_inertness_test.go:buildRecordingProvider":              {"BuildArtifact"},
	"worker_keychain_inertness_test.go:buildPlainRecordingHost":             {"OwnedGoCommand"},
	"worker_keychain_inertness_test.go:recordWorkerProofMetadata":           {"CommandContext"},
}

func checkEnrollmentBuildRoutes(name string, raw []byte) error {
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, name, raw, 0)
	if err != nil {
		return err
	}
	imports := map[string]string{}
	for _, spec := range file.Imports {
		path, _ := strconv.Unquote(spec.Path.Value)
		switch path {
		case enrollmentFixtureImport, cliArtifactImport, "os/exec", "os":
			alias := filepath.Base(path)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			if alias == "." {
				return fmt.Errorf("%s: extra build route dot import %s", fs.Position(spec.Pos()), path)
			}
			imports[alias] = path
		}
	}
	for _, decl := range file.Decls {
		owner := name + ":"
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil {
			owner += fn.Name.Name
		}
		remaining := slices.Clone(otherBuildRoutes[owner])
		consume := func(symbol string) bool {
			index := slices.Index(remaining, symbol)
			if index < 0 {
				return false
			}
			remaining = slices.Delete(remaining, index, index+1)
			return true
		}
		ast.Inspect(decl, func(node ast.Node) bool {
			if err != nil {
				return false
			}
			switch n := node.(type) {
			case *ast.SelectorExpr:
				pkg, ok := n.X.(*ast.Ident)
				if ok && pkg.Obj == nil && !enrollmentBuildSelectorAllowed(imports[pkg.Name], n.Sel.Name, owner, consume) {
					err = fmt.Errorf("%s: extra build route %s", fs.Position(n.Pos()), n.Sel.Name)
				}
			case *ast.CallExpr:
				if command := rawEnrollmentGoCommand(n, imports); command != "" && !consume(command) {
					err = fmt.Errorf("%s: extra build route %s", fs.Position(n.Pos()), command)
				}
			}
			return err == nil
		})
	}
	return err
}

func enrollmentBuildSelectorAllowed(path, selector, owner string, consume func(string) bool) bool {
	switch path {
	case enrollmentFixtureImport:
		switch selector {
		case "OrdinaryBinary":
			return owner == "enrollment_shared_test.go:buildEnrollmentOverlay"
		case "BuildWALOverlay":
			return owner == "enrollment_shared_test.go:buildEnrollmentWALOverlay"
		case "BuildOverlay", "OverlayBase", "SQLiteTraceOverlay", "BarrierOwnerOverlay":
			return false
		}
	case cliArtifactImport:
		switch selector {
		case "AcquireEnrollmentFixture", "FixtureWorkspace", "RunCLICompile", "RunCLICompileContext":
			return false
		case "OwnedGoCommand", "OwnedGoFactory", "BuildArtifact", "BuildArtifactEnvironment", "SharedArtifact", "SharedHost", "RunFixtureCompile", "RunSharedCompile":
			return consume(selector)
		}
	}
	return true
}

func rawEnrollmentGoCommand(call *ast.CallExpr, imports map[string]string) string {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return ""
	}
	pkg, ok := sel.X.(*ast.Ident)
	if !ok || pkg.Obj != nil {
		return ""
	}
	index := 0
	switch {
	case imports[pkg.Name] == "os/exec" && sel.Sel.Name == "CommandContext":
		index = 1
	case imports[pkg.Name] == "os/exec" && (sel.Sel.Name == "Command" || sel.Sel.Name == "LookPath"):
	case imports[pkg.Name] == "os" && sel.Sel.Name == "StartProcess":
	default:
		return ""
	}
	if len(call.Args) > index {
		if literal, ok := call.Args[index].(*ast.BasicLit); ok && literal.Kind == token.STRING {
			path, _ := strconv.Unquote(literal.Value)
			if base := filepath.Base(path); base == "go" || base == "go.exe" {
				return sel.Sel.Name
			}
		}
	}
	return ""
}
