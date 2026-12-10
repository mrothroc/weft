package daemonproto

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
)

// These are the current publication exceptions, pinned by file and name rather
// than inferred from the declarations being checked. Delete entries with their
// compatibility declarations when the alias-removal follow-up lands.
var publicationAliases = map[string][]string{
	"codec.go":               {"DecodeParams", "DecodeDaemonResponse"},
	"dispatch_acceptance.go": {"EnqueueAdmissionFacts", "DecodeEnqueueAdmissionFacts", "DecodeGuardedEnqueueParams", "DecodeGuardedEnqueueResult"},
	"errors.go":              {"CodeInternal", "ErrorKindMalformedLease", "ErrorKindNilDaemonResponse"},
	"redispatch.go":          {"RedispatchClaimant", "MethodTaskReopenForRedispatch", "MethodTaskRestoreEscalated", "DecodeRetiredDispatchParams", "RetiredDispatchMutation"},
	"run_contract.go":        {"RunContractVersion", "WorkerRunContractVersion", "MethodRunContract", "MethodEnqueue", "PoolAdmissionDedupContract", "RunContractResult", "EnqueueParams", "EnqueueResult", "DecodeRunContractResult", "DecodeEnqueueParams", "DecodeEnqueueResult", "DecodeEnqueueResultForNamespace"},
	"run_state.go":           {"ExecutionRefusal"},
	"worker_run_contract.go": {"SupportedWorkerRunContract", "WorkerBindingContractVersion"},
}

var dispatchPayloadAliases = map[string][]string{
	"dispatch_payload.go": {"MethodTaskReopenForRedispatch", "MethodTaskRestoreEscalated", "TaskReopenForRedispatchParams", "TaskRestoreEscalatedParams"},
}

func publicationSourceFiles(t *testing.T, dir string, fset *token.FileSet) []*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var files []*ast.File
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, parser.ParseComments)
		if err != nil {
			t.Fatal(err)
		}
		if !ast.IsGenerated(file) {
			files = append(files, file)
		}
	}
	if len(files) == 0 {
		t.Fatalf("no non-generated source files in %s", dir)
	}
	return files
}

func publicationDeclarationNames(file *ast.File, visit func(*ast.Ident, bool)) {
	imports := map[string]bool{}
	for _, imp := range file.Imports {
		path, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := filepath.Base(path)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = true
	}
	isReexport := func(expr ast.Expr) bool {
		selector, ok := ast.Unparen(expr).(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := selector.X.(*ast.Ident)
		return ok && imports[pkg.Name]
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil {
				visit(d.Name, false)
			}
		case *ast.GenDecl:
			var previous []ast.Expr
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.TypeSpec:
					visit(s.Name, s.Assign.IsValid())
				case *ast.ValueSpec:
					values := s.Values
					if d.Tok == token.CONST && len(values) == 0 {
						values = previous
					}
					previous = values
					for i, name := range s.Names {
						reexport := i < len(values) && isReexport(values[i])
						visit(name, reexport)
					}
				}
			}
		}
	}
}

func publicationCoreNames(files []*ast.File) map[string]bool {
	names := map[string]bool{}
	for _, file := range files {
		publicationDeclarationNames(file, func(name *ast.Ident, _ bool) {
			if name.IsExported() {
				names[name.Name] = true
			}
		})
	}
	return names
}

func publicationViolations(fset *token.FileSet, file *ast.File, core map[string]bool, allowed map[string][]string) []string {
	var violations []string
	publicationDeclarationNames(file, func(name *ast.Ident, reexport bool) {
		if !reexport && !core[name.Name] {
			return
		}
		pos := fset.Position(name.Pos())
		for _, exception := range allowed[filepath.Base(pos.Filename)] {
			if name.Name == exception {
				return
			}
		}
		// These two transport constants predate the publication and are not core
		// aliases. Pin their existing file, name and initializer separately.
		if filepath.Base(pos.Filename) == "errors.go" && legacyTransportDeclaration(file, name.Name) {
			return
		}
		violations = append(violations, fmt.Sprintf("%s:%d: %s: unapproved alias, re-export or same-named core declaration", pos.Filename, pos.Line, name.Name))
	})
	return violations
}

func legacyTransportDeclaration(file *ast.File, name string) bool {
	target := map[string]string{"CodeNotFound": "ProtocolCodeNotFound", "CodeUnauthorized": "ProtocolCodeUnauthorized"}[name]
	if target == "" {
		return false
	}
	transport := ""
	for _, imp := range file.Imports {
		if imp.Path.Value == `"wefthq.dev/weft/core/plugin/transport"` {
			transport = "transport"
			if imp.Name != nil {
				transport = imp.Name.Name
			}
		}
	}
	for _, decl := range file.Decls {
		d, ok := decl.(*ast.GenDecl)
		if !ok || d.Tok != token.CONST {
			continue
		}
		for _, spec := range d.Specs {
			s := spec.(*ast.ValueSpec)
			for i, ident := range s.Names {
				if ident.Name != name || i >= len(s.Values) {
					continue
				}
				selector, ok := s.Values[i].(*ast.SelectorExpr)
				if !ok {
					return false
				}
				pkg, ok := selector.X.(*ast.Ident)
				return ok && pkg.Name == transport && selector.Sel.Name == target
			}
		}
	}
	return false
}

// This guard sees declarations in this package's non-generated source, plus the
// explicitly selected dispatch_payload.go. It does not inspect other packages or
// generated code, type-check bodies, or prove that an allowed delegate is faithful.
func TestDaemonprotoPublicationBoundary(t *testing.T) {
	fset := token.NewFileSet()
	core := publicationCoreNames(publicationSourceFiles(t, "../../../core/plugin/daemonproto", fset))
	for _, file := range publicationSourceFiles(t, ".", fset) {
		for _, violation := range publicationViolations(fset, file, core, publicationAliases) {
			t.Error(violation)
		}
	}
	file, err := parser.ParseFile(fset, "../dispatch_payload.go", nil, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	if ast.IsGenerated(file) {
		t.Fatal("dispatch_payload.go unexpectedly generated")
	}
	for _, violation := range publicationViolations(fset, file, core, dispatchPayloadAliases) {
		t.Error(violation)
	}
}

func TestDaemonprotoPublicationBoundaryMutation(t *testing.T) {
	fset := token.NewFileSet()
	core := publicationCoreNames(publicationSourceFiles(t, "../../../core/plugin/daemonproto", fset))
	control, err := parser.ParseFile(fset, "control.go", "package daemonproto\ntype HostOwnedProbe struct{}", 0)
	if err != nil {
		t.Fatal(err)
	}
	if got := publicationViolations(fset, control, core, publicationAliases); len(got) != 0 {
		t.Fatalf("host-owned control tripped guard: %v", got)
	}

	for _, tc := range []struct{ name, declaration, identifier string }{
		{"alias", "type UnexpectedAlias = public.EnqueueParams", "UnexpectedAlias"},
		{"var", "var UnexpectedVar = public.DecodeParams", "UnexpectedVar"},
		{"const", "const UnexpectedConst = public.MethodEnqueue", "UnexpectedConst"},
		{"type-copy", "type DispatchLifecycleBinding struct{}", "DispatchLifecycleBinding"},
		{"func-copy", "func DispatchRequestDigest() {}", "DispatchRequestDigest"},
		{"const-copy", `const MethodDispatchLifecycleApply = "copied"`, "MethodDispatchLifecycleApply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Only the parser sees these extra declarations; no checkout file is written.
			file, err := parser.ParseFile(fset, "mutation.go", "package daemonproto\nimport public \"wefthq.dev/weft/core/plugin/daemonproto\"\n"+tc.declaration, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, allowed := range []map[string][]string{publicationAliases, dispatchPayloadAliases} {
				got := publicationViolations(fset, file, core, allowed)
				if len(got) != 1 || !strings.Contains(got[0], "mutation.go:3: "+tc.identifier+":") {
					t.Fatalf("mutation did not trip guard with identifier and location: %v", got)
				}
			}
		})
	}
}
