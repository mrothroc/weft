package cli

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"testing"
)

// The audit covers the routing entry points and helpers. Leaf handlers receive
// Cobra's operands and are deliberately outside this inventory.
func TestStartupRoutingUsesCobra(t *testing.T) {
	files := map[string][]string{
		"root.go": {"execute", "initializeApp", "appInitSkipped", "registerStartupPluginCommands", "shouldRegisterStartupPluginCommands",
			"startupHelpRequested", "startupVersionRequested", "rawArgsVerbose", "dbSelectionFromArgs"},
		"startup_routing.go":           {"resolveInvocation", "resolveCommand", "resolveDeclaredCommand"},
		"pluginproxy_bootstrap.go":     {"bootstrapEmbeddedProxyTools"},
		"adhoc_issuer_context.go":      {"issuerContextInvocation", "executeIssuerContext"},
		"tasks_dispatch_foreground.go": {"foregroundDispatchRequested", "foregroundDispatchFormat"},
		"worker_startup.go":            {"isHeadlessStartupInvocation"},
		"worker_log_collector.go":      {"workerCollectorInvocation"},
		"gate.go":                      {"finalizeGateError"},
	}
	// Enumerate the raw vector consumers and the few allowed uses of the
	// resolution's remainder. Changing either list requires auditing the
	// caller, including the scalar readers and the fixed collector frame.
	argvUses := map[string][]string{
		"execute": {
			"resolveInvocation(rootCmd, argv)",
			"configureLogging(rawArgsVerbose(argv))",
			"selectedDB, explicitDB := dbSelectionFromArgs(argv)",
			"bootstrapEmbeddedProxyTools(argv)",
			"workerCollectorInvocation(resolved, argv)",
		},
		"resolveInvocation":      {"resolveCommand(root, argv)", "resolveDeclaredCommand(root, argv, []string{questCatalogCommand}, true)"},
		"resolveCommand":         {"root.Find(argv)"},
		"resolveDeclaredCommand": {"resolveCommand(probe, argv)"},
		// The declaration probe chooses whether to discover the inventory. Its
		// temporary Cobra tree cannot admit a provider or dispatch a command.
		"bootstrapEmbeddedProxyTools": {"resolveInvocation(rootCmd, argv)", "resolveDeclaredCommand(rootCmd, argv, names, true)"},
		"workerCollectorInvocation":   {"len(argv)", "slices.Equal(argv[2:], resolved.remaining)"},
	}
	remainderUses := map[string][]string{
		"execute":                       {"pluginproxy.RejectMCPSyntax(resolved.cmd.CommandPath(), resolved.remaining)", "finalizeGateError(err, resolved.remaining)"},
		"registerStartupPluginCommands": {"resolveDeclaredCommand(rootCmd, resolved.remaining, names, false)"},
		"resolveInvocation":             {"flags.Parse(resolved.remaining)"},
		"startupHelpRequested":          {"flags.Parse(resolved.remaining)"},
		"startupVersionRequested":       {"flags.Parse(resolved.remaining)"},
		"foregroundDispatchFormat":      {"flags.Parse(resolved.remaining)"},
		"workerCollectorInvocation":     {"slices.Equal(argv[2:], resolved.remaining)", "probe.Parse(resolved.remaining)", "flags.Parse(resolved.remaining)"},
		"isHeadlessStartupInvocation":   {"flags.Parse(resolved.remaining)"},
		"issuerContextInvocation":       {"len(resolved.remaining)", "target := resolved.remaining"},
	}
	requiredCalls := map[string][]string{
		"execute": {"resolveInvocation", "workerCollectorInvocation", "isHeadlessStartupInvocation",
			"issuerContextInvocation", "startupVersionRequested", "startupHelpRequested", "bootstrapEmbeddedProxyTools",
			"registerStartupPluginCommands", "ExecuteC", "foregroundDispatchFormat", "finalizeGateError"},
		"initializeApp":                       {"appInitSkipped", "commandRequiresStorageReady"},
		"registerStartupPluginCommands":       {"shouldRegisterStartupPluginCommands", "topName", "commandRequiresStorageReady", "NewWithContext"},
		"shouldRegisterStartupPluginCommands": {"topName", "foregroundDispatchRequested"},
		"foregroundDispatchRequested":         {"foregroundDispatchFormat"},
		"resolveInvocation":                   {"resolveCommand"},
		"resolveCommand":                      {"Find"},
		"resolveDeclaredCommand":              {"resolveCommand"},
	}
	for filename, functions := range files {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, filename, nil, 0)
		if err != nil {
			t.Error(err)
			continue
		}
		targets := make(map[string]bool, len(functions))
		for _, name := range functions {
			targets[name] = false
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := fn.Name.Name
			if name == "firstCommandArg" || name == "gateRunInvocation" {
				t.Errorf("%s: remove the separate routing entry %s", fset.Position(fn.Pos()), name)
			}
			if _, audit := targets[name]; !audit {
				continue
			}
			targets[name] = true
			calls := make(map[string]bool)
			ast.PreorderStack(fn.Body, nil, func(node ast.Node, stack []ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					callee := startupSourceName(node.Fun)
					calls[callee] = true
					if callee == "Find" && name != "resolveCommand" {
						t.Errorf("%s: %s calls Find outside resolveCommand", fset.Position(node.Pos()), name)
					}
					if callee == "firstCommandArg" {
						t.Errorf("%s: %s reclassifies the original arguments", fset.Position(node.Pos()), name)
					}
					if name == "registerStartupPluginCommands" && callee == "NewWithContext" &&
						(len(node.Args) < 9 || startupSourceText(fset, node.Args[8]) != "commandRequiresStorageReady(resolved.topName())") {
						t.Errorf("%s: App readiness must use the resolved top-level command", fset.Position(node.Pos()))
					}
				case *ast.CompositeLit:
					if startupSourceName(node.Type) == "commandResolution" && name != "resolveCommand" {
						t.Errorf("%s: %s constructs a resolution outside the Cobra lookup", fset.Position(node.Pos()), name)
					}
				case *ast.IndexExpr:
					if startupSourceName(node.X) == "skipAppInit" {
						want := "resolved.topName()"
						if name == "appInitSkipped" {
							want = "commandName(topLevelCommand(rootCmd, cmd))"
						}
						if startupSourceText(fset, node.Index) != want {
							t.Errorf("%s: %s indexes skipAppInit with %s, want %s", fset.Position(node.Pos()), name, startupSourceText(fset, node.Index), want)
						}
					}
				case *ast.SelectorExpr:
					if pkg, ok := node.X.(*ast.Ident); ok && pkg.Name == "os" && node.Sel.Name == "Args" {
						if name != "execute" || !startupArgvCapture(node, stack) {
							t.Errorf("%s: %s reads os.Args outside the invocation capture", fset.Position(node.Pos()), name)
						}
					}
					if node.Sel.Name == "remaining" && !startupSourceUseAllowed(fset, stack, remainderUses[name]) {
						t.Errorf("%s: %s uses remaining arguments outside its permitted consumers", fset.Position(node.Pos()), name)
					}
				case *ast.Ident:
					if len(stack) == 0 {
						break
					}
					if name == "issuerContextInvocation" && node.Name == "target" &&
						!startupSourceUseAllowed(fset, stack, []string{
							"target := resolved.remaining", "len(target)", "target = target[:len(target)-1]", "resolveInvocation(rootCmd, target)",
						}) {
						t.Errorf("%s: %s must pass completion operands to the resolver", fset.Position(node.Pos()), name)
					}
					if node.Name != "argv" {
						break
					}
					parent := stack[len(stack)-1]
					if assign, ok := parent.(*ast.AssignStmt); ok && len(assign.Lhs) == 1 && assign.Lhs[0] == node && name == "execute" {
						break
					}
					if !startupSourceUseAllowed(fset, stack, argvUses[name]) {
						t.Errorf("%s: %s uses raw argv outside its permitted calls", fset.Position(node.Pos()), name)
					}
				}
				return true
			})
			for _, required := range requiredCalls[name] {
				if !calls[required] {
					t.Errorf("%s: %s must call %s", fset.Position(fn.Pos()), name, required)
				}
			}
		}
		for name, found := range targets {
			if !found {
				t.Errorf("%s: missing audited routing function %s", filename, name)
			}
		}
	}
	if !t.Failed() {
		t.Log("production routing sites use the shared Cobra lookup and audited argument consumers")
	}
}

func startupSourceName(expr ast.Expr) string {
	switch expr := expr.(type) {
	case *ast.Ident:
		return expr.Name
	case *ast.SelectorExpr:
		return expr.Sel.Name
	}
	return ""
}

func startupArgvCapture(expr *ast.SelectorExpr, stack []ast.Node) bool {
	if len(stack) < 2 {
		return false
	}
	slice, ok := stack[len(stack)-1].(*ast.SliceExpr)
	if !ok || slice.X != expr || slice.High != nil || slice.Max != nil {
		return false
	}
	low, ok := slice.Low.(*ast.BasicLit)
	if !ok || low.Value != "1" {
		return false
	}
	assign, ok := stack[len(stack)-2].(*ast.AssignStmt)
	return ok && len(assign.Lhs) == 1 && startupSourceName(assign.Lhs[0]) == "argv"
}

func startupSourceUseAllowed(fset *token.FileSet, stack []ast.Node, permitted []string) bool {
	for i := len(stack) - 1; i >= 0; i-- {
		switch stack[i].(type) {
		case *ast.CallExpr, *ast.AssignStmt:
			source := startupSourceText(fset, stack[i])
			for _, allowed := range permitted {
				if source == allowed {
					return true
				}
			}
		case *ast.BlockStmt:
			return false
		}
	}
	return false
}

func startupSourceText(fset *token.FileSet, node ast.Node) string {
	var out bytes.Buffer
	_ = format.Node(&out, fset, node)
	return out.String()
}
