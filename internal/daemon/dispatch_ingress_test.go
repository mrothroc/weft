package daemon

import (
	"bytes"
	"encoding/json"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const dispatchModule = "wefthq.dev/weft/"
const cliIngress = "internal/cli/tasks_dispatch.go"
const mcpIngress = "internal/mcp/daemon_enqueue.go"

func TestDispatchIngressSource(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, finding := range dispatchIngressFindings(t, root, nil) {
		t.Error(finding)
	}
}

func TestDispatchIngressMutation(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, mutation := range []struct {
		name, path, old, replacement, finding, helperPath, helper string
	}{
		{"executor import", cliIngress, "import (", "import (\n direct \"" + dispatchModule + "internal/executor\"", "prohibited dispatch import", "", ""},
		{"reconcile bypass", "internal/cli/reconcile.go", "service := cliApp.DaemonTool().ForegroundDispatchService(nil)", "fixtureBypass()\n service := cliApp.DaemonTool().ForegroundDispatchService(nil)", "unclassified call internal/cli.fixtureBypass",
			"internal/cli/reconcile.go", "func fixtureBypass() {}"},
		{"cli bypass", cliIngress, "if _, err := stageRangeFromFlags(cmd);", "fixtureBypass()\n if _, err := stageRangeFromFlags(cmd);", "unclassified call internal/cli.fixtureBypass",
			"internal/cli/tasks_dispatch_foreground.go", "func fixtureBypass() { _ = worker.NewRunOnceExecutor(worker.RunOnceConfig{}) }"},
		{"mcp bypass", mcpIngress, "service := t.dispatchService()", "fixtureBypass()\n service := t.dispatchService()", "unclassified call internal/mcp.fixtureBypass",
			"internal/mcp/daemon.go", "func fixtureBypass() { _ = executor.NewExecutorRegistry() }"},
		{"wrong service receiver", "internal/cli/tasks_dispatch_foreground.go", "service.Dispatch(ctx,", "fixtureService{}.Dispatch(ctx,", "unclassified call (internal/cli.fixtureService).Dispatch",
			"internal/cli/tasks_dispatch_foreground.go", "type fixtureService struct{}\nfunc (fixtureService) Dispatch(context.Context, dispatch.DispatchInput) (dispatch.DispatchOutcome, error) { return dispatch.DispatchOutcome{}, nil }"},
	} {
		t.Run(mutation.name, func(t *testing.T) {
			body, err := os.ReadFile(filepath.Join(root, mutation.path))
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Count(body, []byte(mutation.old)) != 1 {
				t.Fatalf("mutation anchor must occur once: %q", mutation.old)
			}
			body = bytes.Replace(body, []byte(mutation.old), []byte(mutation.replacement), 1)
			overlay := map[string][]byte{mutation.path: body}
			if mutation.helperPath == "" {
				overlay[mutation.path] = append(body, []byte("\nvar _ = direct.NewExecutorRegistry\n")...)
			} else {
				helper, exists := overlay[mutation.helperPath]
				if !exists {
					helper, err = os.ReadFile(filepath.Join(root, mutation.helperPath))
					if err != nil {
						t.Fatal(err)
					}
				}
				overlay[mutation.helperPath] = append(helper, []byte("\n"+mutation.helper+"\n")...)
			}
			findings := dispatchIngressFindings(t, root, overlay)
			for _, finding := range findings {
				if strings.Contains(finding, mutation.path) && strings.Contains(finding, mutation.finding) {
					t.Log(finding)
					return
				}
			}
			t.Fatalf("mutation escaped guard: %v", findings)
		})
	}
}

type dispatchPackage struct {
	ImportPath, Dir, Export string
	GoFiles, CgoFiles       []string
	ImportMap               map[string]string
}

func dispatchIngressFindings(t *testing.T, root string, overlay map[string][]byte) []string {
	t.Helper()
	fset := token.NewFileSet()
	var findings []string
	for _, path := range []string{cliIngress, mcpIngress} {
		file, err := parser.ParseFile(fset, filepath.Join(root, path), overlaySource(overlay, path), parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			for _, banned := range []string{dispatchModule + "internal/executor", dispatchModule + "core/executor"} {
				if name == banned || strings.HasPrefix(name, banned+"/") {
					findings = append(findings, path+":"+strconv.Itoa(fset.Position(spec.Pos()).Line)+": prohibited dispatch import "+name)
				}
			}
		}
	}
	for _, checked := range loadDispatchIngress(t, root, fset, overlay) {
		findings = append(findings, checked.findings(t, fset, root)...)
	}
	return findings
}

func overlaySource(overlay map[string][]byte, path string) any {
	if source, ok := overlay[path]; ok {
		return source
	}
	return nil
}

type dispatchImportData struct {
	types.Importer
	remap map[string]string
}

func (data dispatchImportData) Import(path string) (*types.Package, error) {
	if mapped := data.remap[path]; mapped != "" {
		path = mapped
	}
	return data.Importer.Import(path)
}

type checkedDispatchIngress struct {
	files []*ast.File
	info  *types.Info
}

func loadDispatchIngress(t *testing.T, root string, fset *token.FileSet, overlay map[string][]byte) []checkedDispatchIngress {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-export", "-json", "./internal/cli", "./internal/mcp")
	cmd.Dir = root
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("load dispatch packages: %v", err)
	}
	exports := make(map[string]string)
	var packages []dispatchPackage
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var pkg dispatchPackage
		if err := dec.Decode(&pkg); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		exports[pkg.ImportPath] = pkg.Export
		if pkg.ImportPath == dispatchModule+"internal/cli" || pkg.ImportPath == dispatchModule+"internal/mcp" {
			packages = append(packages, pkg)
		}
	}
	if len(packages) != 2 {
		t.Fatalf("want both ingress packages, got %d", len(packages))
	}
	gc := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) { return os.Open(exports[path]) })
	var checked []checkedDispatchIngress
	for _, pkg := range packages {
		var files []*ast.File
		for _, name := range append(pkg.GoFiles, pkg.CgoFiles...) {
			path := strings.TrimPrefix(pkg.ImportPath, dispatchModule) + "/" + name
			file, err := parser.ParseFile(fset, filepath.Join(root, path), overlaySource(overlay, path), 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, file)
		}
		info := &types.Info{Types: make(map[ast.Expr]types.TypeAndValue), Uses: make(map[*ast.Ident]types.Object), Defs: make(map[*ast.Ident]types.Object), Selections: make(map[*ast.SelectorExpr]*types.Selection)}
		cfg := types.Config{Importer: dispatchImportData{gc, pkg.ImportMap}}
		if _, err := cfg.Check(pkg.ImportPath, fset, files, info); err != nil {
			t.Fatalf("type-check dispatch source: %v", err)
		}
		checked = append(checked, checkedDispatchIngress{files, info})
	}
	return checked
}

type dispatchCalls struct {
	require string
	allow   string
}

var dispatchIngressCalls = map[string]dispatchCalls{
	"internal/cli.submitReconcile": {
		"(*internal/app.App).DaemonTool (*internal/mcp.DaemonTool).ForegroundDispatchService (*internal/daemon/dispatch.Service).Dispatch",
		"errors.New", // Missing composition is a refusal before dispatch.
	},
	"internal/cli.runTasksDispatchCommand": {
		"internal/cli.runTasksForeground internal/cli.runTasksDispatch internal/cli.tasksDispatchInvokerFactory",
		"internal/cli.stageRangeFromFlags internal/cli.renderDispatchOutcome internal/cli.dispatchParamsFromFlags (*github.com/spf13/cobra.Command).OutOrStdout (*github.com/spf13/cobra.Command).Flags (*github.com/spf13/cobra.Command).Context (*github.com/spf13/pflag.FlagSet).GetString (*github.com/spf13/pflag.FlagSet).Changed fmt.Errorf",
	},
	"internal/cli.runTasksDispatch": {
		"(internal/cli.dispatchInvoker).DispatchTask",
		// Diagnosing and rendering a returned admission-policy refusal: no effect.
		// PlacementRefusalForDisplay and renderDispatchOutcome only classify and
		// print a typed named-placement refusal the invoker already returned. For
		// an accepted named run whose workspace step failed, placement.Named,
		// IsDaemonRestartRequired and dispatchWriteText classify the returned
		// error and print the outcome the invoker rendered; json.Unmarshal and
		// PlacementTerminal.Line decode that returned outcome into its line: no effect.
		"fmt.Errorf strings.TrimSpace fmt.Fprintln errors.As internal/daemon/dispatch.AsWorkflowSelectionRefusal internal/cli.classifyDispatch internal/daemon/dispatch.DiagnoseAdmissionPolicy errors.New internal/cli.poolAdmissionRefusalLine internal/daemon/dispatch.PlacementRefusalForDisplay internal/cli.renderDispatchOutcome internal/daemon/placement.Named internal/plugin.IsDaemonRestartRequired errors.Join internal/cli.dispatchWriteText encoding/json.Unmarshal (*internal/daemon/dispatch.PlacementTerminal).Line",
	},
	"internal/cli.defaultDispatchInvoker": {
		"(*internal/app.App).DaemonTool",
		"fmt.Errorf",
	},
	"internal/cli.runTasksForeground": {
		"internal/cli.tasksDispatchInvokerFactory (*internal/app.App).DaemonTool (internal/cli.foregroundServiceProvider).ForegroundDispatchService (*internal/daemon/dispatch.Service).Dispatch internal/cli.renderDispatchAs",
		// Parsing (GetString), input classification (InvalidAdhocInput) and
		// rendering (renderDispatchOutcome, dispatchDiagnosticLine): no effect
		// before dispatch.Service. WithTerminalTimingLogger only attaches a
		// stderr logger (newCLILogger) to the context: no effect either.
		// ActiveBundleTools reads the already loaded tool catalog and
		// taskToolDeclaresAction scans it, after dispatch returns, to choose
		// the gate evaluations hint: no effect.
		// NewLeaseRootRegistry and Close manage the foreground verifier socket.
		// WithLeaseRootRegistrar only attaches it to the context. None admits
		// a lease, registers a workspace or runs an engine outside the service.
		"internal/plugin.NewLeaseRootRegistry (*internal/plugin.LeaseRootRegistry).Close core/plugin.WithLeaseRootRegistrar " +
			"(*internal/app.App).ActiveBundleTools internal/cli.taskToolDeclaresAction core/executor.WithTerminalTimingLogger internal/cli.newCLILogger (*github.com/spf13/pflag.FlagSet).GetString internal/daemon/dispatch.InvalidAdhocInput internal/cli.renderDispatchOutcome internal/cli.dispatchDiagnosticLine internal/cli.stageRangeFromFlags internal/cli.dispatchParamsFromFlags (*github.com/spf13/cobra.Command).OutOrStdout (*github.com/spf13/cobra.Command).Flags (*github.com/spf13/pflag.FlagSet).Changed fmt.Errorf internal/cli.projectRoot path/filepath.Abs path/filepath.EvalSymlinks os/signal.NotifyContext (*github.com/spf13/cobra.Command).Context cancel internal/cli.newDispatchOutput strings.TrimSuffix internal/cli.dispatchTerminalLine (*internal/cli.dispatchOutput).Close errors.Is internal/cli.newForegroundApp errors.New (*internal/cli.dispatchOutput).finish closeApp errors.Join (*internal/cli.dispatchOutput).failure internal/cli.classifyDispatch errors.As",
	},
	"(*internal/mcp.DaemonTool).DispatchTask": {
		"(*internal/mcp.DaemonTool).handle",
		// CommitIdentity.String formats a parsed identity as a wire argument: no effect.
		"errors.New len internal/mcp.resultText (internal/config.CommitIdentity).String",
	},
	"(*internal/mcp.DaemonTool).Handle": {
		"(*internal/mcp.DaemonTool).handle internal/mcp.protocolErrorResult",
		// Argument parsing, the pure ad hoc diagnosis, and rendering a typed
		// named-placement refusal that handle already returned: no effect.
		"internal/mcp.renderPlacementRefusal internal/daemon/placement.Named strings.TrimSpace internal/mcp.StringArg internal/daemon/dispatch.DiagnoseAdhoc internal/daemon/dispatch.DiagnoseAdmissionPolicy internal/mcp.renderPoolDispatchRefusal errors.As internal/daemon/dispatch.AsWorkflowSelectionRefusal (internal/daemon/dispatch.WorkflowSelectionRefusal).Reason (internal/daemon/dispatch.WorkflowSelectionRefusal).Diagnostic (internal/daemon/dispatch.WorkflowSelectionRefusal).Remedy (*internal/daemon/dispatch.ProjectWorkflowInvalidError).Path (*internal/daemon/dispatch.ProjectWorkflowInvalidError).Line",
	},
	"(*internal/mcp.DaemonTool).handle": {
		"(*internal/mcp.DaemonTool).handleEnqueue",
		// Argument parsing and rendering an early ad hoc refusal: no effect.
		"strings.TrimSpace internal/mcp.StringArg internal/mcp.renderAdhocDispatchOutcome slices.Contains github.com/mark3labs/mcp-go/mcp.NewToolResultError fmt.Sprintf internal/mcp.projectlessDaemonAction internal/mcp.protocolErrorResult validateBindings (error).Error internal/mcp.daemonActionRequiresRegistry internal/mcp.CheckGate internal/mcp.SanitizeError",
	},
	"(*internal/mcp.DaemonTool).handleEnqueue": {
		"(*internal/mcp.DaemonTool).dispatchService (*internal/daemon/dispatch.Service).SnapshotConfig (*internal/daemon/dispatch.Service).PrepareDispatch (*internal/daemon/dispatch.PreparedDispatch).FinalizeSession (*internal/daemon/dispatch.PreparedDispatch).Submit",
		// Argument parsing and input classification: no effect. placement.Named is
		// a pure name predicate; namedDispatchFailure only renders an error that
		// PrepareDispatch or Submit already returned. renderNamedAcceptedFailure
		// renders the accepted run, workspace state and observation refusal
		// Submit returned.
		"internal/daemon/placement.Named internal/mcp.namedDispatchFailure internal/mcp.renderNamedAcceptedFailure strings.TrimSpace internal/mcp.StringArg internal/daemon/dispatch.InvalidAdhocInput internal/daemon/dispatch.AsWorkflowSelectionRefusal internal/daemon/dispatch.DiagnoseAdmissionPolicy errors.As github.com/mark3labs/mcp-go/mcp.NewToolResultError (error).Error internal/mcp.decodeDispatchInput internal/mcp.JsonResult (*internal/mcp.DaemonTool).addEngineRecommendation internal/mcp.renderAdhocDispatchOutcome",
	},
	"(*internal/mcp.DaemonTool).dispatchService": {
		"(*internal/mcp.DaemonTool).newDispatchService",
		"",
	},
	"(*internal/mcp.DaemonTool).ForegroundDispatchService": {
		"(*internal/mcp.DaemonTool).ForegroundDispatchServiceWithOptions",
		"",
	},
	"(*internal/mcp.DaemonTool).ForegroundDispatchServiceWithOptions": {
		"(*internal/mcp.DaemonTool).newDispatchService",
		"",
	},
	"(*internal/mcp.DaemonTool).newDispatchService": {
		"internal/daemon/dispatch.NewService",
		"configured wrap",
	},
}

func dispatchSymbol(object types.Object) string {
	switch object := object.(type) {
	case *types.Func:
		return strings.ReplaceAll(object.FullName(), dispatchModule, "")
	case *types.Var:
		if object.Pkg() != nil && object.Parent() == object.Pkg().Scope() {
			return strings.TrimPrefix(object.Pkg().Path(), dispatchModule) + "." + object.Name()
		}
		return object.Name()
	case *types.Builtin:
		return object.Name()
	}
	return ""
}

func (c checkedDispatchIngress) object(expr ast.Expr) types.Object {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return c.info.ObjectOf(expr)
	case *ast.SelectorExpr:
		return c.info.ObjectOf(expr.Sel)
	}
	return nil
}

func (c checkedDispatchIngress) findings(t *testing.T, fset *token.FileSet, root string) []string {
	t.Helper()
	var findings []string
	report := func(n ast.Node, message string) {
		pos := fset.Position(n.Pos())
		findings = append(findings, strings.TrimPrefix(pos.Filename, root+string(filepath.Separator))+":"+strconv.Itoa(pos.Line)+": "+message)
	}
	found := make(map[string]bool)
	var relevantPackage string
	for _, file := range c.files {
		relevantPackage = file.Name.Name
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := dispatchSymbol(c.info.Defs[fn.Name])
			rule, registered := dispatchIngressCalls[name]
			if !registered {
				continue
			}
			found[name] = true
			body := ast.Node(fn.Body)
			if name == "(*internal/mcp.DaemonTool).handle" {
				body = enqueuePath(fn.Body)
				if body == nil {
					report(fn, "missing enqueue case")
					continue
				}
			}
			c.checkCalls(body, rule, report)
			c.checkDispatchBindings(name, fn.Body, report)
		}
	}
	if relevantPackage == "cli" {
		c.checkCommandRegistration(report)
	}
	for name := range dispatchIngressCalls {
		if strings.Contains(name, "internal/"+relevantPackage+".") && !found[name] {
			findings = append(findings, "missing dispatch function "+name)
		}
	}
	return findings
}

func enqueuePath(body *ast.BlockStmt) ast.Node {
	for i, statement := range body.List {
		switchStmt, ok := statement.(*ast.SwitchStmt)
		if !ok {
			continue
		}
		for _, statement := range switchStmt.Body.List {
			clause := statement.(*ast.CaseClause)
			for _, value := range clause.List {
				if literal, ok := value.(*ast.BasicLit); ok && literal.Value == `"enqueue"` {
					prefix := append([]ast.Stmt(nil), body.List[:i]...)
					return &ast.BlockStmt{Lbrace: body.Lbrace, List: append(prefix, clause.Body...), Rbrace: body.Rbrace}
				}
			}
		}
	}
	return nil
}

// Follow the values that actually carry authority and outcomes between calls.
// The constructors are covered separately by the resolved call rules.
func (c checkedDispatchIngress) checkDispatchBindings(name string, body *ast.BlockStmt, report func(ast.Node, string)) {
	var pairs [][2]string
	var renders map[string]string
	switch name {
	case "internal/cli.submitReconcile":
		pairs = [][2]string{{"(*internal/daemon/dispatch.Service).Dispatch", "(*internal/mcp.DaemonTool).ForegroundDispatchService"}}
	case "internal/cli.runTasksForeground":
		pairs = [][2]string{{"(*internal/daemon/dispatch.Service).Dispatch", "(internal/cli.foregroundServiceProvider).ForegroundDispatchService"}}
		renders = map[string]string{"internal/cli.renderDispatchAs": "(*internal/daemon/dispatch.Service).Dispatch"}
	case "(*internal/mcp.DaemonTool).handleEnqueue":
		pairs = [][2]string{
			{"(*internal/daemon/dispatch.Service).SnapshotConfig", "(*internal/mcp.DaemonTool).dispatchService"},
			{"(*internal/daemon/dispatch.Service).PrepareDispatch", "(*internal/mcp.DaemonTool).dispatchService"},
			{"(*internal/daemon/dispatch.PreparedDispatch).Submit", "(*internal/daemon/dispatch.Service).PrepareDispatch"},
			{"(*internal/daemon/dispatch.PreparedDispatch).FinalizeSession", "(*internal/daemon/dispatch.Service).PrepareDispatch"},
		}
		renders = map[string]string{"internal/mcp.renderAdhocDispatchOutcome": "(*internal/daemon/dispatch.PreparedDispatch).Submit"}
	default:
		return
	}
	origins := make(map[types.Object]string)
	ambiguous := make(map[types.Object]bool)
	ast.Inspect(body, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Lhs) == 0 || len(assign.Rhs) != 1 {
			return true
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok {
			return true
		}
		first := c.object(assign.Lhs[0])
		origin := dispatchSymbol(c.object(call.Fun))
		if origins[first] != "" && origins[first] != origin {
			ambiguous[first] = true
		}
		origins[first] = origin
		return true
	})
	used := make(map[string]bool)
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		name := dispatchSymbol(c.object(call.Fun))
		for _, pair := range pairs {
			if name == pair[0] {
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || origins[c.object(selector.X)] != pair[1] || ambiguous[c.object(selector.X)] {
					report(call, "dispatch receiver does not come from "+pair[1])
				}
			}
		}
		if origin, exists := renders[name]; exists {
			for _, arg := range call.Args {
				obj := c.object(arg)
				used[name] = used[name] || origins[obj] == origin && !ambiguous[obj]
			}
		}
		return true
	})
	for render := range renders {
		if !used[render] {
			report(body, "dispatch outcome does not feed "+render)
		}
	}
}

func (c checkedDispatchIngress) checkCommandRegistration(report func(ast.Node, string)) {
	var commandRoot, factoryRoot, registered, runE bool
	var commandFile *ast.File
	for _, file := range c.files {
		if file.Name.Name != "cli" {
			continue
		}
		for _, decl := range file.Decls {
			switch decl := decl.(type) {
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Names) != 1 || len(value.Values) != 1 {
						continue
					}
					switch value.Names[0].Name {
					case "tasksDispatchCmd":
						call, ok := value.Values[0].(*ast.CallExpr)
						commandRoot = ok && dispatchSymbol(c.object(call.Fun)) == "internal/cli.newTasksDispatchCommand"
						commandFile = file
					case "tasksDispatchInvokerFactory":
						factoryRoot = dispatchSymbol(c.object(value.Values[0])) == "internal/cli.defaultDispatchInvoker"
					}
				}
			case *ast.FuncDecl:
				switch decl.Name.Name {
				case "init":
					ast.Inspect(decl.Body, func(n ast.Node) bool {
						call, ok := n.(*ast.CallExpr)
						if ok && dispatchSymbol(c.object(call.Fun)) == "internal/cli/pluginproxy.RegisterStaticSubcommand" && len(call.Args) == 2 &&
							dispatchSymbol(c.object(call.Args[1])) == "internal/cli.tasksDispatchCmd" {
							value := c.info.Types[call.Args[0]].Value
							registered = registered || value != nil && value.Kind() == constant.String && constant.StringVal(value) == "tasks"
						}
						return true
					})
				case "newTasksDispatchCommand":
					ast.Inspect(decl.Body, func(n ast.Node) bool {
						field, ok := n.(*ast.KeyValueExpr)
						if !ok {
							return true
						}
						key, ok := field.Key.(*ast.Ident)
						fn, closure := field.Value.(*ast.FuncLit)
						if ok && key.Name == "RunE" && closure {
							runE = true
							c.checkCalls(fn.Body, dispatchCalls{require: "internal/cli.runTasksDispatchCommand"}, report)
						}
						return true
					})
				}
			}
		}
	}
	if commandFile == nil {
		commandFile = c.files[0]
	}
	if !commandRoot || !factoryRoot || !registered || !runE {
		report(commandFile, "missing Cobra dispatch registration, RunE route or production invoker")
	}
}

func (c checkedDispatchIngress) checkCalls(body ast.Node, rule dispatchCalls, report func(ast.Node, string)) {
	seen := make(map[string]bool)
	targets := make(map[ast.Expr]bool)
	ast.Inspect(body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fun := ast.Unparen(call.Fun)
		targets[fun] = true
		if _, literal := fun.(*ast.FuncLit); literal {
			return true // The walk also checks calls inside the closure.
		}
		if c.info.Types[call.Fun].IsType() {
			return true
		}
		name := dispatchSymbol(c.object(call.Fun))
		seen[name] = true
		if !strings.Contains(" "+rule.require+" "+rule.allow+" ", " "+name+" ") || name == "" {
			report(call, "unclassified call "+name)
		}
		return true
	})
	ast.Inspect(body, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && !targets[sel] {
			if selection := c.info.Selections[sel]; selection != nil && selection.Kind() != types.FieldVal {
				method := dispatchSymbol(selection.Obj())
				switch method {
				case "(*internal/cli.dispatchOutput).wrap", "(*internal/app.App).Close", "(*internal/mcp.DaemonTool).listModelCatalog":
					return true
				}
				report(sel, "dispatch method captured outside an approved call: "+method)
			}
		}
		return true
	})
	for _, required := range strings.Fields(rule.require) {
		if !seen[required] {
			report(body, "missing resolved call "+required)
		}
	}
}
