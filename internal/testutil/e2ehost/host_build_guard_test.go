package e2ehost

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/testutil/sourcefiles"
)

func TestHostBuildGuardRejectsNewPackage(t *testing.T) {
	root := t.TempDir()
	gitfixture.Run(t, root, "init", "--template=", "-q")
	dir := filepath.Join(root, "newpackage")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	source := "package newpackage\nimport \"os/exec\"\nvar _ = exec.Command(\"go\", \"build\", \"-o\", \"fixture\", \"./cmd/" + "weft\")\n"
	if err := os.WriteFile(filepath.Join(dir, "raw_test.go"), []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	rows, err := classifyHostBuilds(t, root)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].classification != "unclassified" || !strings.Contains(rows[0].location, "newpackage/raw_test.go:3") {
		t.Fatalf("expected rejection of raw host build, got %+v", rows)
	}
}

func TestHostBuildGuardClassifiesVerificationShimArgvAsNonBuild(t *testing.T) {
	const file = "tools/verification-go-test/main_test.go"
	const function = "TestRunDelegatesShimInvocationsWithoutStaging"
	stack := []ast.Node{&ast.FuncDecl{Name: ast.NewIdent(function)}}
	got := classifyHostReference(file, "literal", stack, nil)
	if got.classification != "non-build" || got.context != function || got.reason != "argv passed to a stub callback; no host compilation" {
		t.Fatalf("verification shim argv classified as %+v, want documented non-build reference", got)
	}
}

type hostBuildMatch struct {
	location, kind, context, classification, reason string
}

func TestHostBuildsUseAnOwner(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	rows, err := classifyHostBuilds(t, root)
	if err != nil {
		t.Fatal(err)
	}
	// Corpus measurement recorded in host-build-inventory-final.md. Update
	// this expectation when an owner or a measured route changes.
	want := map[string]int{"owner": 6, "routed": 12, "non-build": 14}
	got := make(map[string]int)
	for _, row := range rows {
		got[row.classification]++
		t.Logf("%s\t%s\t%s\t%s\t%s", row.location, row.kind, row.context, row.classification, row.reason)
		if row.classification == "unclassified" {
			t.Errorf("%s: host package reference via %s requires a build owner or a documented non-build entry", row.location, row.context)
		}
	}
	for classification, count := range want {
		if got[classification] != count {
			t.Errorf("host build inventory has %d %s references, want %d", got[classification], classification, count)
		}
	}
	assertScriptHostBuilders(t, root)
	ah, err := os.ReadFile(filepath.Join(root, "test/e2e/testdata/ah/prepare.py"))
	if err != nil || strings.Count(string(ah), `"./tools/e2e-test"`) != 1 {
		t.Fatalf("AH must compile the registered test host builder: %v", err)
	}
}

func assertScriptHostBuilders(t *testing.T, root string) {
	t.Helper()
	for _, fixture := range []struct {
		path, route, oldRoute string
	}{
		{"test/e2e/testdata/ah/prepare.py", `run([str(host_builder), "build-test-host", "-development-make"`, `run(["make", "build"]`},
	} {
		source, err := os.ReadFile(filepath.Join(root, fixture.path))
		if err != nil {
			t.Error(err)
			continue
		}
		if strings.Count(string(source), fixture.route) != 1 || strings.Contains(string(source), fixture.oldRoute) {
			t.Errorf("%s: test host must use the registered e2e-test build entry", fixture.path)
		}
	}
}

func classifyHostBuilds(t *testing.T, root string) ([]hostBuildMatch, error) {
	t.Helper()
	fset := token.NewFileSet()
	var rows []hostBuildMatch
	for _, rel := range sourcefiles.Go(t, root) {
		slashPath := "/" + rel
		if strings.Contains(slashPath, "/node_modules/") {
			continue
		}
		filename := filepath.Join(root, filepath.FromSlash(rel))
		file, err := parser.ParseFile(fset, filename, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		aliases := map[string]string{}
		for _, spec := range file.Imports {
			importPath, _ := strconv.Unquote(spec.Path.Value)
			name := filepath.Base(importPath)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			aliases[name] = importPath
		}
		var stack []ast.Node
		ast.Inspect(file, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if kind := hostReference(node, aliases); kind != "" {
				row := classifyHostReference(rel, kind, stack, aliases)
				row.location = fmt.Sprintf("%s:%d", rel, fset.Position(node.Pos()).Line)
				row.kind = kind
				rows = append(rows, row)
			}
			stack = append(stack, node)
			return true
		})
	}
	return rows, nil
}

func hostReference(node ast.Node, aliases map[string]string) string {
	switch node := node.(type) {
	case *ast.BasicLit:
		if IsHostTarget(stringLiteral(node)) {
			return "literal"
		}
	case *ast.CallExpr:
		name := hostCallee(node.Fun, aliases)
		if (name == "path.Join" || name == "path/filepath.Join") && len(node.Args) >= 2 &&
			stringLiteral(node.Args[len(node.Args)-2]) == "cmd" && stringLiteral(node.Args[len(node.Args)-1]) == "weft" {
			return "join"
		}
	}
	return ""
}

func stringLiteral(node ast.Node) string {
	if literal, ok := node.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		value, _ := strconv.Unquote(literal.Value)
		return value
	}
	return ""
}

func hostCallee(expr ast.Expr, aliases map[string]string) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		if pkg, ok := expr.X.(*ast.Ident); ok {
			if importPath := aliases[pkg.Name]; importPath != "" {
				return importPath + "." + expr.Sel.Name
			}
			return pkg.Name + "." + expr.Sel.Name
		}
	}
	return ""
}

var hostBuildOwners = map[string]string{
	"internal/testutil/e2ehost/host.go":               "shared and specialty host compiler",
	"internal/testutil/cliartifact/artifact_cache.go": "cached host compiler",
	"internal/testutil/cliartifact/owner_command.go":  "owned Go command",
}

const cliArtifactImport = "wefthq.dev/weft/internal/testutil/cliartifact"

func routedHostBuild(file, callee string) bool {
	switch callee {
	case cliArtifactImport + ".OwnedGoCommand", cliArtifactImport + ".BuildArtifact",
		cliArtifactImport + ".BuildArtifactEnvironment", cliArtifactImport + ".SharedArtifact":
		return true
	case "OwnedGoCommand", "BuildArtifact", "BuildArtifactEnvironment", "buildArtifact", "sharedArtifact":
		return filepath.ToSlash(filepath.Dir(file)) == "internal/testutil/cliartifact"
	case "buildExecutionCredentialBinary", "buildExecutionCredentialBinaryExplicit":
		return filepath.ToSlash(filepath.Dir(file)) == "internal/cli/processtest"
	}
	return false
}

var nonHostBuildReferences = map[[2]string]string{
	{"internal/testutil/cliartifact/artifact_cache_controls_test.go", "artifactKey"}:                   "cache input comparison",
	{"internal/testutil/cliartifact/artifact_cache_controls_test.go", "target"}:                        "constant for an intentionally invalid, non-executed artifact build",
	{"internal/testutil/cliartifact/artifact_cache_controls_test.go", "TestRunFixtureCompileCommands"}: "compiler argv table data",
	{"internal/testutil/cliartifact/phase2_controls_test.go", "ArtifactKey"}:                           "cache input comparison",
	{"internal/testutil/cliartifact/deploy_review_test.go", "artifactKeyEnvironment"}:                  "cache input comparison",
	{"tools/lint-core-purity/report_test.go", "TestHardGateScope_NewDirectoriesFlagSDLCImport"}:        "package list for the purity report",
	{"tools/e2e-test/host_test.go", "TestBuildTestHostCommand"}:                                        "synthetic package directory for the build command test",
	{"internal/testutil/e2ehost/host_test.go", "os.MkdirAll"}:                                          "directory for the synthetic host fixture",
	{"tools/verification-go-test/main_test.go", "TestRunDelegatesShimInvocationsWithoutStaging"}:       "argv passed to a stub callback; no host compilation",
}

func classifyHostReference(file, kind string, stack []ast.Node, aliases map[string]string) hostBuildMatch {
	row := hostBuildMatch{classification: "unclassified", context: "no-call"}
	var declaration, valueName, ownerCall string
	for _, node := range stack {
		switch node := node.(type) {
		case *ast.FuncDecl:
			declaration = node.Name.Name
		case *ast.ValueSpec:
			if len(node.Names) == 1 {
				valueName = node.Names[0].Name
			}
		case *ast.CallExpr:
			if name := hostCallee(node.Fun, aliases); name != "" {
				row.context = name
				if ownerCall == "" && routedHostBuild(file, name) {
					ownerCall = name
				}
			}
		}
	}
	if reason := hostBuildOwners[file]; reason != "" {
		row.classification, row.reason = "owner", reason
	} else if ownerCall != "" {
		row.classification, row.context, row.reason = "routed", ownerCall, "registered build entry"
	} else if file == "internal/cli/processtest/worker_keychain_inertness_test.go" &&
		declaration == "buildPlainRecordingHost" && kind == "join" && row.context == "no-call" {
		row.classification, row.context, row.reason = "owner", declaration, "single raw-leaf overlay verified before execution"
	} else {
		keys := []string{row.context}
		if row.context == "no-call" {
			keys = append(keys, valueName, declaration)
		}
		for _, key := range keys {
			if reason := nonHostBuildReferences[[2]string{file, key}]; reason != "" {
				row.classification, row.context, row.reason = "non-build", key, reason
				break
			}
		}
	}
	return row
}
