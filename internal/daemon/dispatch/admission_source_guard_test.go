package dispatch

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type runSourceInventory struct{ files, mints, mintCalls, allocations, hostAllocations, advanceCalls, writes int }
type identitySourceGuard struct {
	set       *token.FileSet
	inventory runSourceInventory
}

func inspectRunIdentitySources(root string) (inventory runSourceInventory, err error) {
	confined, err := os.OpenRoot(root)
	if err != nil {
		return inventory, err
	}
	defer func() { err = errors.Join(err, confined.Close()) }()
	sources := confined.FS()
	g := identitySourceGuard{set: token.NewFileSet()}
	for _, dir := range []string{"core", "internal", "plugins"} {
		err := fs.WalkDir(sources, dir, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if entry.IsDir() {
				// Exported provider conformance cases are test infrastructure,
				// like testutil, despite requiring ordinary Go source files.
				// Keep the exception exact so similarly named runtime packages
				// remain inside the production identity census.
				if path == "core/plugin/daemonproto/conformancetest" {
					return filepath.SkipDir
				}
				switch entry.Name() {
				case "vendor", "testdata", "testutil", ".git":
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			source, err := fs.ReadFile(sources, path)
			if err != nil {
				return err
			}
			file, err := parser.ParseFile(g.set, path, source, 0)
			if err != nil {
				return err
			}
			g.inventory.files++
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					if values, ok := decl.(*ast.GenDecl); ok && (values.Tok == token.VAR || values.Tok == token.CONST) {
						fn = &ast.FuncDecl{Name: ast.NewIdent("package initializer"), Body: &ast.BlockStmt{List: []ast.Stmt{&ast.DeclStmt{Decl: values}}}}
					} else {
						continue
					}
				}
				if fn.Body == nil {
					continue
				}
				if err := g.function(path, file, fn); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return g.inventory, err
		}
	}
	if g.inventory.mints == 0 || g.inventory.mintCalls == 0 || g.inventory.allocations == 0 || g.inventory.advanceCalls == 0 || g.inventory.writes == 0 {
		return g.inventory, fmt.Errorf("empty run identity inventory (required mint, journal call, attempt owner, grant call and writes): %+v", g.inventory)
	}
	if g.inventory.mints != 1 || g.inventory.mintCalls != 1 || g.inventory.allocations != 1 || g.inventory.hostAllocations != 1 {
		return g.inventory, fmt.Errorf("run identity requires one mint/journal owner and declared pool/host attempt allocators: %+v", g.inventory)
	}
	return g.inventory, nil
}

func (g *identitySourceGuard) failure(node ast.Node, message string) error {
	return fmt.Errorf("%s: %s", g.set.Position(node.Pos()), message)
}

func forbiddenRunSource(name string) string {
	switch strings.ToLower(strings.ReplaceAll(name, "_", "")) {
	case "taskid":
		return "TaskID"
	case "executionid":
		return "ExecutionID"
	case "retrycount":
		return "RetryCount"
	case "leasegeneration", "generation":
		return "lease_generation"
	}
	return ""
}

// Track local aliases without accepting a helper call as a new mint authority.
func runSource(expr ast.Expr, aliases map[string][]ast.Expr, seen map[string]bool) string {
	var found string
	ast.Inspect(expr, func(node ast.Node) bool {
		if found != "" {
			return false
		}
		switch value := node.(type) {
		case *ast.SelectorExpr:
			found = forbiddenRunSource(value.Sel.Name)
		case *ast.Ident:
			found = forbiddenRunSource(value.Name)
			if found == "" && !seen[value.Name] {
				seen[value.Name] = true
				for _, origin := range aliases[value.Name] {
					if found = runSource(origin, aliases, seen); found != "" {
						break
					}
				}
			}
		case *ast.IndexExpr:
			if key, ok := value.Index.(*ast.BasicLit); ok && key.Kind == token.STRING {
				name, err := strconv.Unquote(key.Value)
				if err == nil {
					found = forbiddenRunSource(name)
				}
			}
		}
		return found == ""
	})
	return found
}

func functionAliases(fn *ast.FuncDecl) map[string][]ast.Expr {
	aliases := map[string][]ast.Expr{}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		switch value := node.(type) {
		case *ast.AssignStmt:
			if len(value.Lhs) == len(value.Rhs) {
				for i, left := range value.Lhs {
					if name, ok := left.(*ast.Ident); ok {
						aliases[name.Name] = append(aliases[name.Name], value.Rhs[i])
					}
				}
			}
		case *ast.ValueSpec:
			if len(value.Names) == len(value.Values) {
				for i, name := range value.Names {
					aliases[name.Name] = append(aliases[name.Name], value.Values[i])
				}
			}
		}
		return true
	})
	return aliases
}

func (g *identitySourceGuard) identityWrite(path string, fn *ast.FuncDecl, field string, expr ast.Expr, aliases map[string][]ast.Expr) error {
	g.inventory.writes++
	if source := runSource(expr, aliases, map[string]bool{}); source != "" {
		return g.failure(expr, "forbidden identity source "+source+" for "+field)
	}
	if field == "RunID" {
		if storedReservationRunCopy(path, fn, expr) {
			return nil
		}
		if selector, ok := expr.(*ast.SelectorExpr); ok && selector.Sel.Name == "RunID" {
			return nil
		}
		if call, ok := expr.(*ast.CallExpr); ok && len(call.Args) == 0 {
			// Resolve and PublishPreparation share this one transactional mint.
			if name, ok := call.Fun.(*ast.Ident); ok && name.Name == "mint" && fn.Name.Name == "resolve" && strings.HasSuffix(filepath.ToSlash(path), "/dispatch/admissionstore/store.go") {
				g.inventory.mintCalls++
				return nil
			}
		}
		return g.failure(expr, "unreviewed RunID source; require the journal's zero-input mint or an identity copy")
	}
	// The provider reads its independent stored counter, never a fencing generation.
	if fn.Name.Name == "readQueueRun" || (fn.Name.Name == "Acquire" && filepath.ToSlash(path) == "internal/daemon/adhoclease/store.go") {
		call, ok := expr.(*ast.CallExpr)
		if ok && len(call.Args) == 1 {
			name, named := call.Fun.(*ast.Ident)
			arg, argNamed := call.Args[0].(*ast.Ident)
			if named && argNamed && name.Name == "uint64" && arg.Name == "attempt" {
				return nil
			}
		}
	}
	if selector, ok := expr.(*ast.SelectorExpr); ok && selector.Sel.Name == "Attempt" {
		return nil
	}
	return g.failure(expr, "unreviewed Attempt source; require the stored acquisition counter or an identity copy")
}

var hostAttemptAssignment = regexp.MustCompile(`(?i)\battempt_counter\s*=\s*([^,;]+)`)

var attemptAssignment = regexp.MustCompile(`(?i)\brun_attempt\s*=\s*([^,;]+)`)

// Inspect the complete concatenation, not an isolated literal whose opening
// comparison can look like an assignment. Opaque operands carry no SQL tokens;
// as with the other source checks, arbitrary interprocedural SQL is not resolved.
func sqlChainParents(body ast.Node) map[ast.Node]ast.Node {
	parents := map[ast.Node]ast.Node{}
	var stack []ast.Node
	ast.Inspect(body, func(node ast.Node) bool {
		if node == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		if len(stack) > 0 {
			parents[node] = stack[len(stack)-1]
		}
		stack = append(stack, node)
		return true
	})
	return parents
}

func sqlChainRoot(expr ast.Expr, parents map[ast.Node]ast.Node) ast.Expr {
	for {
		switch parent := parents[expr].(type) {
		case *ast.BinaryExpr:
			if parent.Op != token.ADD {
				return expr
			}
			expr = parent
		case *ast.ParenExpr:
			expr = parent
		default:
			return expr
		}
	}
}

func sqlChainText(expr ast.Expr) string {
	switch value := expr.(type) {
	case *ast.BinaryExpr:
		if value.Op == token.ADD {
			return sqlChainText(value.X) + sqlChainText(value.Y)
		}
	case *ast.ParenExpr:
		return sqlChainText(value.X)
	case *ast.BasicLit:
		if value.Kind == token.STRING {
			text, err := strconv.Unquote(value.Value)
			if err == nil {
				return text
			}
		}
	}
	return "\x00"
}

// Only preceding predicate context permits a read. SET remains an assignment
// context through commas, parentheses and boolean RHS expressions. Quoted text
// and comments cannot introduce a predicate context; unknown fragments fail closed.
func runAttemptReadContext(sql string) bool {
	read, writing := false, false
	var enclosing []struct{ read, writing bool }
	for i := 0; i < len(sql); {
		switch {
		case strings.HasPrefix(sql[i:], "--"):
			end := strings.IndexByte(sql[i:], '\n')
			if end < 0 {
				return read
			}
			i += end + 1
		case strings.HasPrefix(sql[i:], "/*"):
			end := strings.Index(sql[i+2:], "*/")
			if end < 0 {
				return false
			}
			i += end + 4
		case sql[i] == '\'' || sql[i] == '"' || sql[i] == '`' || sql[i] == '[':
			quote := sql[i]
			if quote == '[' {
				quote = ']'
			}
			i++
			for i < len(sql) {
				if sql[i] == quote {
					i++
					if i >= len(sql) || sql[i] != quote {
						break
					}
				}
				i++
			}
		case sql[i] == '(':
			enclosing = append(enclosing, struct{ read, writing bool }{read, writing})
			i++
		case sql[i] == ')':
			if len(enclosing) > 0 {
				outer := enclosing[len(enclosing)-1]
				enclosing = enclosing[:len(enclosing)-1]
				read, writing = outer.read, outer.writing
			}
			i++
		case sql[i] == ';':
			read, writing = false, false
			i++
		case sql[i] == '_' || unicode.IsLetter(rune(sql[i])):
			start := i
			for i < len(sql) && (sql[i] == '_' || unicode.IsLetter(rune(sql[i])) || unicode.IsDigit(rune(sql[i]))) {
				i++
			}
			switch strings.ToUpper(sql[start:i]) {
			case "SET", "INSERT", "VALUES":
				read, writing = false, true
			case "WHERE", "ON":
				read, writing = true, false
			case "AND", "OR", "NOT":
				read = !writing
			case "SELECT", "FROM", "UPDATE", "RETURNING", "GROUP", "ORDER", "LIMIT":
				read = false
			}
		default:
			i++
		}
	}
	return read
}

func (g *identitySourceGuard) function(path string, file *ast.File, fn *ast.FuncDecl) error {
	aliases := functionAliases(fn)
	var hostViolation error
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		value, ok := node.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			return true
		}
		text, err := strconv.Unquote(value.Value)
		if err != nil {
			hostViolation = err
			return false
		}
		assignment := hostAttemptAssignment
		for _, match := range assignment.FindAllStringSubmatch(text, -1) {
			rhs := strings.ReplaceAll(strings.TrimSpace(match[1]), " ", "")
			if rhs != "attempt_counter+1" || fn.Name.Name != "Acquire" || filepath.ToSlash(path) != "internal/daemon/adhoclease/store.go" {
				hostViolation = g.failure(value, "host attempt allocation must increment only its independent stored counter in Acquire")
				return false
			}
			g.inventory.hostAllocations++
		}
		return hostViolation == nil
	})
	if hostViolation != nil {
		return hostViolation
	}
	if fn.Name.Name == "mintRunID" {
		var violation error
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if ret, ok := node.(*ast.ReturnStmt); ok {
				for _, result := range ret.Results {
					if source := runSource(result, aliases, map[string]bool{}); source != "" {
						violation = g.failure(result, "forbidden identity source "+source+" for RunID")
						break
					}
					call, ok := result.(*ast.CallExpr)
					if !ok || len(call.Args) != 0 {
						violation = g.failure(result, "run mint forwarding must call the zero-input entropy owner")
						break
					}
					name := ""
					switch callee := call.Fun.(type) {
					case *ast.Ident:
						name = callee.Name
					case *ast.SelectorExpr:
						name = callee.Sel.Name
					}
					if name != "newRunID" && name != "MintRunID" {
						violation = g.failure(result, "run mint forwarding must call the declared entropy owner")
					}
				}
			}
			return violation == nil
		})
		if violation != nil {
			return violation
		}
	}
	if fn.Name.Name == "runAttemptAdvance" && (fn.Recv != nil || len(fn.Type.Params.List) != 0 || len(fn.Body.List) != 1) {
		return g.failure(fn, "attempt allocator must have no inputs and one independent increment return")
	}
	if fn.Name.Name == "newRunID" {
		g.inventory.mints++
		if fn.Recv != nil || len(fn.Type.Params.List) != 0 || len(fn.Body.List) != 1 {
			return g.failure(fn, "run mint owner must have no inputs and one entropy return")
		}
		ret, ok := fn.Body.List[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return g.failure(fn, "run mint owner must return UUID entropy")
		}
		if source := runSource(ret.Results[0], aliases, map[string]bool{}); source != "" {
			return g.failure(ret, "forbidden identity source "+source+" for RunID")
		}
		call, called := ret.Results[0].(*ast.CallExpr)
		if !called || len(call.Args) != 0 {
			return g.failure(ret, "run mint owner must return zero-input UUID entropy")
		}
		sel, selected := call.Fun.(*ast.SelectorExpr)
		if !selected || sel.Sel.Name != "NewString" {
			return g.failure(ret, "run mint owner must return UUID entropy")
		}
		pkg, named := sel.X.(*ast.Ident)
		imported := false
		for _, spec := range file.Imports {
			importPath, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			alias := "uuid"
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			if named && pkg.Name == alias && importPath == "github.com/google/uuid" {
				imported = true
			}
		}
		if !imported {
			return g.failure(ret, "run mint entropy import must be github.com/google/uuid")
		}
	}
	var violation error
	parents := sqlChainParents(fn.Body)
	checkedSQL := map[ast.Expr]bool{}
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if violation != nil {
			return false
		}
		switch value := node.(type) {
		case *ast.CallExpr:
			name := ""
			switch callee := value.Fun.(type) {
			case *ast.Ident:
				name = callee.Name
			case *ast.SelectorExpr:
				name = callee.Sel.Name
			}
			if name == "newRunID" || name == "mintRunID" || name == "MintRunID" || name == "runAttemptAdvance" {
				if len(value.Args) != 0 {
					violation = g.failure(value, "identity allocator call must have no correlation inputs")
				}
				if name == "runAttemptAdvance" {
					g.inventory.advanceCalls++
				}
			}
		case *ast.CompositeLit:
			name := ""
			switch typ := value.Type.(type) {
			case *ast.SelectorExpr:
				name = typ.Sel.Name
			case *ast.Ident:
				name = typ.Name
			}
			if name == "RunAdmission" || name == "RunBinding" {
				for _, elt := range value.Elts {
					pair, ok := elt.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					key, ok := pair.Key.(*ast.Ident)
					if !ok {
						continue
					}
					if key.Name == "RunID" || key.Name == "Attempt" {
						violation = g.identityWrite(path, fn, key.Name, pair.Value, aliases)
						if violation != nil {
							break
						}
					}
				}
			}
		case *ast.AssignStmt:
			if len(value.Lhs) == len(value.Rhs) {
				for i, left := range value.Lhs {
					if selector, ok := left.(*ast.SelectorExpr); ok && (selector.Sel.Name == "RunID" || selector.Sel.Name == "Attempt") {
						violation = g.identityWrite(path, fn, selector.Sel.Name, value.Rhs[i], aliases)
						if violation != nil {
							break
						}
					}
				}
			}
		case *ast.BasicLit:
			if value.Kind != token.STRING {
				break
			}
			sql, err := strconv.Unquote(value.Value)
			if err != nil {
				violation = err
				break
			}
			chain := sqlChainRoot(value, parents)
			text := sqlChainText(chain)
			matches := attemptAssignment.FindAllStringSubmatchIndex(text, -1)
			if checkedSQL[chain] {
				matches = nil
			}
			checkedSQL[chain] = true
			for _, assignment := range matches {
				if runAttemptReadContext(text[:assignment[0]]) {
					continue
				}
				rhs := strings.TrimSpace(text[assignment[2]:assignment[3]])
				for _, name := range strings.FieldsFunc(rhs, func(r rune) bool { return r != '_' && !unicode.IsLetter(r) }) {
					if source := forbiddenRunSource(name); source != "" {
						violation = g.failure(value, "forbidden identity source "+source+" for run_attempt")
						break
					}
				}
				if violation != nil {
					break
				}
				if rhs != "run_attempt + 1" || fn.Name.Name != "runAttemptAdvance" {
					violation = g.failure(value, "run_attempt allocation must increment only its independent counter in runAttemptAdvance")
					break
				}
				g.inventory.allocations++
			}
			if fn.Name.Name == "readQueueRun" && strings.Contains(sql, "SELECT") && strings.Contains(sql, "FROM task_queue") {
				columns := strings.Split(strings.Split(sql, "FROM")[0], ",")
				if len(columns) == 0 || strings.TrimSpace(columns[len(columns)-1]) != "run_attempt" {
					violation = g.failure(value, "run_attempt read must use its independent stored counter, never lease_generation")
				}
			}
		}
		return violation == nil
	})
	return violation
}
