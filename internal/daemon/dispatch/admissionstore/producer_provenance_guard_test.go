package admissionstore

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const admissionOwnerPackage = "wefthq.dev/weft/internal/daemon/dispatch/admissionstore"
const admissionOwnerDirectory = "internal/daemon/dispatch/admissionstore"

type admissionProducer struct{ directory, file, function string }

var admissionProductionProducers = []admissionProducer{
	// Existing-only operator conversion under the shared owner reservation.
	{"internal/cli", "adhoc_enable_wal.go", "runAdhocEnableWAL"},
	{"internal/cli", "adhoc_enroll.go", "runAdhocEnroll"},
	{"internal/cli", "adhoc_issuer_context.go", "exportIssuerContext"},
	{"internal/cli", "dispatch_recovery.go", "runDispatchRecovery"},
	{"internal/cli", "workspace_recovery.go", "workspaceRecoveryAuthority"},
	{"internal/daemon/dispatch", "admission.go", "(*Service).journal"},
	{"internal/daemon/dispatch", "admission.go", "(*Service).journalAt"},
	{"internal/daemon/dispatch", "dispatch.go", "(*PreparedDispatch).Submit"},
	// Existing-only read of the frozen ad hoc config while a late completion
	// receipt is reconciled on a host read.
	{"internal/daemon/dispatch", "late_complete.go", "(lateRead).probe"},
	// Read-only maintenance inventory; H-B design P10 admission capture.
	{"internal/daemon/maintenance/m0inventory", "handoff.go", "(*NativeM0).captureAdmission"},
}

// admissionOwnerConstructors are the store.go constructors permitted to call
// New and build Store values without being production consumers. The test-only
// constructor is separately refused in production code by
// TestNewWithBusyTimeoutForTestProductionGuard.
var admissionOwnerConstructors = []admissionProducer{
	{admissionOwnerDirectory, "store.go", "New"},
	{admissionOwnerDirectory, "store.go", "NewWithBusyTimeoutForTest"},
}

type admissionProducerFile struct {
	name       string
	tree       *ast.File
	imports    map[string]string
	localTypes map[string][]admissionProducerType
}

type admissionProducerType struct {
	file                    *admissionProducerFile
	typeExpr                ast.Expr
	start, end, declaration token.Pos
}

func admissionEnclosingProducer(file *admissionProducerFile, pos token.Pos) admissionProducer {
	out := admissionProducer{path.Dir(file.name), path.Base(file.name), "<package>"}
	for _, decl := range file.tree.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Body == nil || pos < fn.Body.Pos() || pos > fn.Body.End() {
			continue
		}
		out.function = fn.Name.Name
		if fn.Recv != nil {
			switch receiver := fn.Recv.List[0].Type.(type) {
			case *ast.StarExpr:
				if id, ok := receiver.X.(*ast.Ident); ok {
					out.function = "(*" + id.Name + ")." + out.function
				}
			case *ast.Ident:
				out.function = "(" + receiver.Name + ")." + out.function
			}
		}
		break
	}
	return out
}

func admissionUnparen(expr ast.Expr) ast.Expr {
	for {
		p, ok := expr.(*ast.ParenExpr)
		if !ok {
			return expr
		}
		expr = p.X
	}
}

func admissionConstructorReference(expr ast.Expr, file *admissionProducerFile) bool {
	switch node := expr.(type) {
	case *ast.SelectorExpr:
		id, ok := node.X.(*ast.Ident)
		return ok && node.Sel.Name == "New" && file.imports[id.Name] == admissionOwnerPackage
	case *ast.Ident:
		if node.Name != "New" {
			return false
		}
		return path.Dir(file.name) == admissionOwnerDirectory || file.imports["."] == admissionOwnerPackage
	}
	return false
}

func admissionStoreType(expr ast.Expr, file *admissionProducerFile, types map[string]admissionProducerType, seen map[string]bool) bool {
	expr = admissionUnparen(expr)
	var key string
	switch node := expr.(type) {
	case *ast.Ident:
		var local *admissionProducerType
		for _, candidate := range file.localTypes[node.Name] {
			if candidate.start <= node.Pos() && node.Pos() < candidate.end && candidate.declaration <= node.Pos() && (local == nil || local.start < candidate.start) {
				copy := candidate
				local = &copy
			}
		}
		if local != nil {
			localKey := file.name + ":" + strconv.Itoa(int(local.declaration))
			if seen[localKey] {
				return false
			}
			seen[localKey] = true
			return admissionStoreType(local.typeExpr, file, types, seen)
		}
		if node.Name == "Store" && (path.Dir(file.name) == admissionOwnerDirectory || file.imports["."] == admissionOwnerPackage) {
			return true
		}
		key = path.Dir(file.name) + "/" + node.Name
	case *ast.IndexExpr:
		return admissionStoreType(node.X, file, types, seen)
	case *ast.IndexListExpr:
		return admissionStoreType(node.X, file, types, seen)
	case *ast.SelectorExpr:
		id, ok := node.X.(*ast.Ident)
		if !ok {
			return false
		}
		imported := file.imports[id.Name]
		if imported == admissionOwnerPackage && node.Sel.Name == "Store" {
			return true
		}
		const module = "wefthq.dev/weft/"
		if !strings.HasPrefix(imported, module) {
			return false
		}
		key = strings.TrimPrefix(imported, module) + "/" + node.Sel.Name
	default:
		return false
	}
	if seen[key] {
		return false
	}
	seen[key] = true
	definition, ok := types[key]
	return ok && admissionStoreType(definition.typeExpr, definition.file, types, seen)
}

func checkAdmissionStoreProducers(sources map[string][]byte) error {
	set := token.NewFileSet()
	names := make([]string, 0, len(sources))
	for name := range sources {
		names = append(names, name)
	}
	sort.Strings(names)
	files := make([]*admissionProducerFile, 0, len(names))
	types := map[string]admissionProducerType{}
	for _, name := range names {
		tree, err := parser.ParseFile(set, name, sources[name], parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		file := &admissionProducerFile{name: name, tree: tree, imports: map[string]string{}, localTypes: map[string][]admissionProducerType{}}
		for _, spec := range tree.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			alias := path.Base(imported)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			file.imports[alias] = imported
		}
		for _, decl := range tree.Decls {
			if group, ok := decl.(*ast.GenDecl); ok && group.Tok == token.TYPE {
				for _, spec := range group.Specs {
					t := spec.(*ast.TypeSpec)
					types[path.Dir(name)+"/"+t.Name.Name] = admissionProducerType{file: file, typeExpr: t.Type}
				}
			}
		}
		var stack []ast.Node
		var blocks []*ast.BlockStmt
		ast.Inspect(tree, func(node ast.Node) bool {
			if node == nil {
				if _, ok := stack[len(stack)-1].(*ast.BlockStmt); ok {
					blocks = blocks[:len(blocks)-1]
				}
				stack = stack[:len(stack)-1]
				return true
			}
			if block, ok := node.(*ast.BlockStmt); ok {
				blocks = append(blocks, block)
			}
			if spec, ok := node.(*ast.TypeSpec); ok && len(blocks) > 0 {
				block := blocks[len(blocks)-1]
				file.localTypes[spec.Name.Name] = append(file.localTypes[spec.Name.Name], admissionProducerType{file: file, typeExpr: spec.Type, start: block.Pos(), end: block.End(), declaration: spec.Pos()})
			}
			stack = append(stack, node)
			return true
		})
		files = append(files, file)
	}
	positions := map[admissionProducer]token.Position{}
	for _, file := range files {
		for _, decl := range file.tree.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
				positions[admissionEnclosingProducer(file, fn.Body.Pos())] = set.Position(fn.Pos())
			}
		}
	}
	allowed := map[admissionProducer]bool{}
	for _, producer := range admissionProductionProducers {
		allowed[producer] = false
	}
	for _, producer := range admissionOwnerConstructors {
		allowed[producer] = true
	}
	owner := admissionProducer{admissionOwnerDirectory, "store.go", "New"}
	for _, file := range files {
		direct := map[ast.Expr]bool{}
		nonReference := map[ast.Expr]bool{}
		ast.Inspect(file.tree, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.CallExpr:
				direct[admissionUnparen(n.Fun)] = true
			case *ast.SelectorExpr:
				nonReference[n.Sel] = true
			case *ast.FuncDecl:
				nonReference[n.Name] = true
			case *ast.TypeSpec:
				nonReference[n.Name] = true
			case *ast.KeyValueExpr:
				nonReference[n.Key] = true
			case *ast.ValueSpec:
				for _, name := range n.Names {
					nonReference[name] = true
				}
			case *ast.Field:
				for _, name := range n.Names {
					nonReference[name] = true
				}
			}
			return true
		})
		var failure error
		ast.Inspect(file.tree, func(node ast.Node) bool {
			if failure != nil {
				return false
			}
			if expr, ok := node.(ast.Expr); ok && !nonReference[expr] && admissionConstructorReference(expr, file) {
				producer := admissionEnclosingProducer(file, expr.Pos())
				_, approved := allowed[producer]
				if !approved || !direct[expr] {
					failure = fmt.Errorf("%s: unapproved admission store producer (%s)", set.Position(expr.Pos()), producer.function)
				} else {
					allowed[producer] = true
				}
			}
			if literal, ok := node.(*ast.CompositeLit); ok && admissionStoreType(literal.Type, file, types, map[string]bool{}) {
				producer := admissionEnclosingProducer(file, literal.Pos())
				if _, approved := allowed[producer]; !approved && producer != owner {
					failure = fmt.Errorf("%s: unapproved admission Store literal (%s)", set.Position(literal.Pos()), producer.function)
				}
			}
			return true
		})
		if failure != nil {
			return failure
		}
	}
	for _, producer := range admissionProductionProducers {
		if !allowed[producer] {
			position, found := positions[producer]
			if !found {
				position = token.Position{Filename: producer.directory + "/" + producer.file, Line: 1}
			}
			return fmt.Errorf("%s: allowed admission store producer %s no longer calls New", position, producer.function)
		}
	}
	return nil
}

func TestAdmissionStoreProductionProducers(t *testing.T) {
	// The test binary starts in its package directory; all reads remain scoped
	// to the repository root, including reads from the WalkDir callback.
	root, err := os.OpenRoot("../../../..")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := root.Close(); err != nil {
			t.Error(err)
		}
	}()
	if _, err := root.Stat("go.work"); err != nil {
		t.Fatal(err)
	}
	sources := map[string][]byte{}
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			// test/ includes non-_test.go e2e fixture code, never production.
			if name == "test" || (name != "." && strings.HasPrefix(entry.Name(), ".")) || entry.Name() == "vendor" || entry.Name() == "testdata" || entry.Name() == "node_modules" {
				return fs.SkipDir
			}
			return nil
		}
		if path.Ext(name) != ".go" || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		body, err := root.ReadFile(name)
		if err == nil {
			sources[name] = body
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := checkAdmissionStoreProducers(sources); err != nil {
		t.Fatal(err)
	}
}

func admissionProducerFixtures() map[string][]byte {
	declarations := map[string][]string{}
	for _, producer := range admissionProductionProducers {
		declaration := "func " + producer.function
		switch producer.function {
		case "(*Service).journal":
			declaration = "func (s *Service) journal"
		case "(*Service).journalAt":
			declaration = "func (s *Service) journalAt"
		case "(*PreparedDispatch).Submit":
			declaration = "func (p *PreparedDispatch) Submit"
		case "(*NativeM0).captureAdmission":
			declaration = "func (n *NativeM0) captureAdmission"
		case "(lateRead).probe":
			declaration = "func (r lateRead) probe"
		}
		key := producer.directory + "/" + producer.file
		declarations[key] = append(declarations[key], declaration+`(){a.New("")}`)
	}
	sources := map[string][]byte{}
	for file, funcs := range declarations {
		sources[file] = []byte(`package fixture; import a "` + admissionOwnerPackage + `"; ` + strings.Join(funcs, "; "))
	}
	sources[admissionOwnerDirectory+"/store.go"] = []byte(`package admissionstore;func New(path string)*Store{return &Store{path:path}}`)
	return sources
}

func TestAdmissionStoreProducerGuardControls(t *testing.T) {
	if err := checkAdmissionStoreProducers(admissionProducerFixtures()); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"call":          `package outsider;import a "` + admissionOwnerPackage + `";func outside(){a.New("")}`,
		"reference":     `package outsider;import a "` + admissionOwnerPackage + `";var factory=a.New`,
		"dot":           `package outsider;import . "` + admissionOwnerPackage + `";func outside(){New("")}`,
		"literal":       `package outsider;import a "` + admissionOwnerPackage + `";var store=a.Store{}`,
		"local-alias":   `package outsider;import a "` + admissionOwnerPackage + `";func outside(){type Alias=a.Store;_ = Alias{}}`,
		"generic-alias": `package outsider;import a "` + admissionOwnerPackage + `";type Alias[T any]=a.Store;var store=Alias[int]{}`,
		"type-alias":    `package outsider;import a "` + admissionOwnerPackage + `";type Alias=a.Store;var store=Alias{}`,
	} {
		t.Run(name, func(t *testing.T) {
			sources := admissionProducerFixtures()
			sources["internal/outsider/producer.go"] = []byte(body)
			if err := checkAdmissionStoreProducers(sources); err == nil || !strings.Contains(err.Error(), "internal/outsider/producer.go:") {
				t.Fatalf("foreign producer escaped guard: %v", err)
			}
		})
	}
	t.Run("cross-package-alias", func(t *testing.T) {
		sources := admissionProducerFixtures()
		sources["internal/alias/types.go"] = []byte(`package alias;import a "` + admissionOwnerPackage + `";type StoreAlias=a.Store`)
		sources["internal/outsider/producer.go"] = []byte(`package outsider;import a "wefthq.dev/weft/internal/alias";var store=a.StoreAlias{}`)
		if err := checkAdmissionStoreProducers(sources); err == nil {
			t.Fatal("cross-package Store alias escaped guard")
		}
	})
	t.Run("wrong-function", func(t *testing.T) {
		sources := admissionProducerFixtures()
		key := "internal/cli/adhoc_enroll.go"
		sources[key] = append(sources[key], []byte(`;func outsider(){a.New("")}`)...)
		if err := checkAdmissionStoreProducers(sources); err == nil {
			t.Fatal("allowed file admitted a different producer function")
		}
	})
	t.Run("wrong-receiver", func(t *testing.T) {
		sources := admissionProducerFixtures()
		key := "internal/daemon/dispatch/admission.go"
		sources[key] = append(sources[key], []byte(`;func(s *Other)journal(){a.New("")}`)...)
		if err := checkAdmissionStoreProducers(sources); err == nil {
			t.Fatal("allowed method name admitted a different receiver")
		}
	})
	t.Run("stale-call", func(t *testing.T) {
		sources := admissionProducerFixtures()
		key := "internal/cli/adhoc_enroll.go"
		sources[key] = []byte("package fixture\n\nfunc runAdhocEnroll() {}\n")
		if err := checkAdmissionStoreProducers(sources); err == nil || !strings.Contains(err.Error(), key+":3:") || !strings.Contains(err.Error(), "no longer calls New") {
			t.Fatalf("stale function did not identify its declaration: %v", err)
		}
	})
	t.Run("stale", func(t *testing.T) {
		for _, producer := range admissionProductionProducers {
			sources := admissionProducerFixtures()
			delete(sources, producer.directory+"/"+producer.file)
			if err := checkAdmissionStoreProducers(sources); err == nil || !strings.Contains(err.Error(), "no longer calls New") {
				t.Fatalf("stale producer escaped guard: %v", err)
			}
		}
	})
}
