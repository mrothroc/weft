package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strings"
	"testing"
)

// This derived guard covers the pre-Cobra creating paths without invoking the
// executable. Direct entry-point tests separately exercise the runtime gates.
func startupBarrierOrdered(source []byte) bool {
	file, err := parser.ParseFile(token.NewFileSet(), "root.go", source, 0)
	if err != nil {
		return false
	}
	var begin, finish, firstEffect token.Pos
	entryForwarded := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Name.Name == "Execute" && fn.Recv == nil {
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok {
					if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "execute" {
						if capture, ok := selector.X.(*ast.CallExpr); ok {
							if name, ok := capture.Fun.(*ast.Ident); ok && name.Name == "newInvocation" {
								entryForwarded = true
							}
						}
					}
				}
				return true
			})
		}
		if !ok || fn.Name.Name != "execute" || fn.Recv == nil {
			continue
		}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := ""
			switch f := call.Fun.(type) {
			case *ast.Ident:
				name = f.Name
			case *ast.SelectorExpr:
				if qualifier, ok := f.X.(*ast.Ident); ok {
					name = qualifier.Name + "." + f.Sel.Name
				}
			}
			switch name {
			case "maintenance.StartHost":
				begin = call.Pos()
			case "finishMaintenanceScope":
				finish = call.Pos()
			case "runtimepath.ResolveForProject", "bootstrapEmbeddedProxyTools", "registerStartupPluginCommands":
				if firstEffect == 0 || call.Pos() < firstEffect {
					firstEffect = call.Pos()
				}
			}
			return true
		})
	}
	return entryForwarded && begin != 0 && finish > begin && firstEffect > finish
}
func TestM0StartupEnrollmentBeforeCreatingPaths(t *testing.T) {
	source, err := os.ReadFile("root.go")
	if err != nil {
		t.Fatal(err)
	}
	if !startupBarrierOrdered(source) {
		t.Fatal("creating bootstrap paths precede retained enrollment")
	}
	mutant := []byte(strings.Replace(string(source), "maintenance.StartHost(rootCmd.Context()", "maintenance.StartHostOmitted(rootCmd.Context()", 1))
	brokenEntry := []byte(strings.Replace(string(source), "newInvocation().execute()", "newInvocation().executeOmitted()", 1))
	if startupBarrierOrdered(brokenEntry) {
		t.Fatal("startup guard accepted omitted invocation forwarding")
	}
	if startupBarrierOrdered(mutant) {
		t.Fatal("startup guard accepted omitted enrollment")
	}
}
