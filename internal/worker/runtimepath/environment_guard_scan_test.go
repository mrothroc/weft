package runtimepath

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"
	"strings"
)

// These callers belong to the later worker/cache injection subsystems. New
// runtime readers must not join this migration list.
var deferredRuntimeReaders = map[string]int{
	"internal/worker/runtimeregistry/runtimeregistry.go:DefaultBaseDir":     1,
	"internal/worker/runtimeregistry/runtimeregistry.go:New":                1,
	"internal/worker/runtimeregistry/runtimeregistry.go:GeneratedPaths":     1,
	"internal/plugin/bundled_cache.go:bundledCacheRoot":                     1,
	"internal/plugin/bundled_cache.go:bundledDefaultCacheRoot":              2,
	"internal/plugin/runtime_cache.go:validateBundledRuntimeDestination":    2,
	"internal/plugin/runtime_cache.go:validateBundledRuntimeCache":          2,
	"internal/plugin/runtime_cache.go:prepareBundledRuntimeCache":           2,
	"internal/cli/daemon_worker_workspace.go:buildManagedWorkerProvisioner": 1,
}

func scanRuntimeEnvironmentSource(filename string, source []byte) ([]string, error) {
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, filename, source, 0)
	if err != nil {
		return nil, err
	}
	aliases := map[string]string{}
	for _, imp := range file.Imports {
		p, _ := strconv.Unquote(imp.Path.Value)
		name := p[strings.LastIndex(p, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		aliases[name] = p
	}
	findings := []string{}
	declarations := append([]ast.Decl(nil), file.Decls...)
	initializer := &ast.BlockStmt{}
	for _, decl := range file.Decls {
		if g, ok := decl.(*ast.GenDecl); ok && g.Tok != token.IMPORT {
			initializer.List = append(initializer.List, &ast.DeclStmt{Decl: g})
		}
	}
	declarations = append(declarations, &ast.FuncDecl{Name: ast.NewIdent("initializer"), Body: initializer})
	for _, decl := range declarations {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		site := filename + ":" + fn.Name.Name
		capture := filename == "internal/worker/runtimepath/inputs.go" && fn.Name.Name == "Capture" || filename == "internal/worker/runtimepath/process_inputs.go" && fn.Name.Name == "CaptureProcess"
		root := site == "internal/cli/runtime_inputs.go:newInvocation" || site == "internal/cli/auth_exec.go:newAuthExecCommand" || site == "internal/cli/auth_exec.go:issueExecutionCredential" || site == "internal/cli/daemon_runtime.go:defaultDaemonRunner" || site == "cmd/weft-local/main.go:newChildInvocation" || site == "internal/cli/root.go:Execute" || site == "internal/app/app.go:NewWithContext" || site == "cmd/weft-local/main.go:runWithTrace" || site == "internal/daemon/maintenance/maintenancetest/intent.go:PublishIntent" || site == "internal/daemon/maintenance/cohort_host.go:StartHost" || site == "internal/daemon/maintenance/cohort_host.go:PrepareHostStart" || site == "internal/daemon/maintenance/cohort_host.go:StartHostChild" || site == "internal/cli/daemon_runtime.go:prepareSchedulerRuntime" || site == "internal/cli/daemon_runtime.go:loadDaemonSchedulerPlugins" || site == "internal/cli/daemon_scheduler.go:runSchedulerMode" || site == "internal/cli/scheduler.go:runSchedulerStart" || site == "internal/cli/worker_start.go:runWorkerStart" || site == "internal/cli/worker_start.go:runWorkerStartForeground" || site == "internal/cli/worker_start.go:runWorkerStartDetached" || site == "internal/cli/worker_start.go:runHeadlessWorkerChild"
		legacyOwner := filename == "internal/worker/runtimepath/runtimepath.go" && (fn.Name.Name == "Current" || fn.Name.Name == "authorityRoot" || fn.Name.Name == "CandidateAuthorityRoot" || fn.Name.Name == "ResolveForProject")
		remaining := deferredRuntimeReaders[site]
		allowDeferred := func() bool { remaining--; return remaining >= 0 }
		explicitCurrent := map[token.Pos]bool{}
		explicitValidation := map[token.Pos]bool{}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok && len(call.Args) > 0 {
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Current" {
					explicitCurrent[sel.Pos()] = true
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "ValidateCurrentForProject" && len(call.Args) > 1 && call.Ellipsis == token.NoPos {
					supplied := true
					if literal, ok := call.Args[1].(*ast.CompositeLit); ok && len(literal.Elts) == 0 {
						supplied = false
					}
					if id, ok := call.Args[1].(*ast.Ident); ok && id.Name == "nil" {
						supplied = false
					}
					explicitValidation[sel.Pos()] = supplied
				}
			}
			return true
		})
		captures := 0
		values := map[string]string{}
		getters := map[string]bool{}
		var value func(ast.Expr) string
		value = func(e ast.Expr) string {
			switch n := e.(type) {
			case *ast.BasicLit:
				s, _ := strconv.Unquote(n.Value)
				return s
			case *ast.Ident:
				if v, ok := values[n.Name]; ok {
					return v
				}
				if file.Name.Name == "runtimepath" {
					if n.Name == "Env" {
						return Env
					}
					if n.Name == "AuthorityEnv" {
						return AuthorityEnv
					}
				}
				return ""
			case *ast.SelectorExpr:
				if n.Sel.Name == "Env" {
					return Env
				}
				if n.Sel.Name == "TaskTokenEnvKey" {
					return "WEFT_TASK_TOKEN"
				}
				if n.Sel.Name == "AuthorityEnv" {
					return AuthorityEnv
				}
			case *ast.BinaryExpr:
				if n.Op == token.ADD {
					return value(n.X) + value(n.Y)
				}
			}
			return ""
		}
		isGetter := func(e ast.Expr) bool {
			if id, ok := e.(*ast.Ident); ok {
				return getters[id.Name]
			}
			s, ok := e.(*ast.SelectorExpr)
			if !ok {
				return false
			}
			id, ok := s.X.(*ast.Ident)
			return ok && (aliases[id.Name] == "os" || aliases[id.Name] == "syscall") && (s.Sel.Name == "Getenv" || s.Sel.Name == "LookupEnv")
		}
		report := func(n ast.Node) {
			findings = append(findings, fmt.Sprintf("%s: runtime configuration must be supplied by composition", fs.Position(n.Pos())))
		}
		for _, d := range file.Decls {
			if g, ok := d.(*ast.GenDecl); ok {
				for _, spec := range g.Specs {
					if v, ok := spec.(*ast.ValueSpec); ok {
						for j, name := range v.Names {
							if j < len(v.Values) {
								values[name.Name] = value(v.Values[j])
								getters[name.Name] = isGetter(v.Values[j])
							}
						}
					}
				}
			}
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ValueSpec:
				for i, name := range x.Names {
					if i < len(x.Values) {
						values[name.Name] = value(x.Values[i])
						getters[name.Name] = isGetter(x.Values[i])
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && i < len(x.Rhs) {
						values[id.Name] = value(x.Rhs[i])
						getters[id.Name] = isGetter(x.Rhs[i])
					}
				}
			case *ast.SelectorExpr:
				if id, ok := x.X.(*ast.Ident); ok && aliases[id.Name] == "os" && filename == "internal/cli/auth_exec.go" && (x.Sel.Name == "Environ" || x.Sel.Name == "LookupEnv" || x.Sel.Name == "Getenv") && site != "internal/cli/auth_exec.go:issueExecutionCredentialWithInputs" {
					report(x)
				}
				if id, ok := x.X.(*ast.Ident); ok && aliases[id.Name] == "context" && x.Sel.Name == "WithValue" && (filename == "internal/cli/runtime_inputs.go" || strings.HasPrefix(filename, "internal/worker/runtimepath/inputs") || filename == "internal/worker/runtimepath/process_inputs.go") {
					report(x)
				}

				if id, ok := x.X.(*ast.Ident); ok && aliases[id.Name] == "os" && strings.HasPrefix(filename, "internal/worker/runtimepath/") && !capture {
					switch x.Sel.Name {
					case "UserHomeDir", "TempDir", "Environ":
						report(x)
					}
				}
				if id, ok := x.X.(*ast.Ident); ok && strings.HasSuffix(aliases[id.Name], "/worker/runtimepath") {
					switch x.Sel.Name {
					case "Capture", "CaptureProcess":
						captures++
						if !root || captures > 1 {
							report(x)
						}
					case "Current", "AuthorityRoot", "ExistingAuthorityRoot", "CandidateAuthorityRoot", "ResolveForProject", "ValidateCurrentForProject":
						if x.Sel.Name == "ValidateCurrentForProject" && explicitValidation[x.Pos()] {
							break
						}
						if x.Sel.Name == "Current" && explicitCurrent[x.Pos()] {
							break
						}
						if !allowDeferred() {
							report(x)
						}
					}
				}
			case *ast.CallExpr:
				if isGetter(x.Fun) && len(x.Args) > 0 && (value(x.Args[0]) == Env || value(x.Args[0]) == AuthorityEnv || filename == "internal/cli/auth_exec.go" && value(x.Args[0]) == "WEFT_TASK_TOKEN") && !capture && !allowDeferred() {
					report(x)
				}
				if id, ok := x.Fun.(*ast.Ident); ok && (id.Name == "Capture" || id.Name == "CaptureProcess") && strings.HasPrefix(filename, "internal/worker/runtimepath/") && !legacyOwner && !capture && fn.Name.Name != "validateCurrentForProject" {
					report(x)
				}
			}
			return true
		})
	}
	return findings, nil
}
