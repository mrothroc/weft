package dispatch

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const workflowClassifierOwner = "internal/daemon/dispatch/workflow_start_state.go"

// This syntactic guard covers declared outcome roles and direct discrimination
// of the public vocabulary/types. It does not claim interprocedural equivalence.
func scanWorkflowClassifiers(root string) ([]string, error) {
	var findings []string
	owners, files := 0, 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if path != root && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "vendor" || entry.Name() == "testdata" || entry.Name() == "test") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		files++
		imports := map[string]string{}
		for _, spec := range file.Imports {
			name, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return err
			}
			alias := filepath.Base(name)
			if spec.Name != nil {
				alias = spec.Name.Name
			}
			imports[alias] = name
		}
		report := func(node ast.Node, reason string) {
			findings = append(findings, fmt.Sprintf("%s:%d: second workflow-start classification rule: %s", rel, set.Position(node.Pos()).Line, reason))
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			owner := rel == workflowClassifierOwner && fn.Name.Name == "ClassifyWorkflowStartStateError" && fn.Recv == nil
			if owner {
				owners++
				continue
			}
			if fn.Name.Name == "ClassifyWorkflowStartStateError" {
				report(fn, "classifier declaration outside dispatch owner")
			}
			if !strings.HasPrefix(rel, "internal/") && !strings.HasPrefix(rel, "cmd/") {
				continue // Core decodes facts and providers emit facts; this guards host policy.
			}
			if fn.Type.Results != nil {
				ast.Inspect(fn.Type.Results, func(node ast.Node) bool {
					if id, ok := node.(*ast.Ident); ok && id.Name == "WorkflowStartStateOutcome" {
						report(node, "outcome-producing function outside owner")
					}
					return true
				})
			}
			if fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.BinaryExpr:
					if n.Op == token.EQL || n.Op == token.NEQ {
						if workflowKindExpr(n.X, imports) || workflowKindExpr(n.Y, imports) {
							report(n, "wire-kind comparison outside owner")
						}
					}
				case *ast.CaseClause:
					for _, value := range n.List {
						if workflowKindExpr(value, imports) {
							report(n, "wire-kind switch outside owner")
						}
					}
				case *ast.SelectorExpr:
					alias, ok := n.X.(*ast.Ident)
					if ok && imports[alias.Name] == "wefthq.dev/weft/core/plugin/daemonproto" && (n.Sel.Name == "WorkflowStartUnavailableError" || n.Sel.Name == "WorkflowStartTaskNotFoundError") {
						report(n, "typed failure discrimination outside owner")
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if files == 0 || owners != 1 {
		findings = append(findings, fmt.Sprintf("workflow-start owner inventory: files=%d owners=%d; require exactly one owner", files, owners))
	}
	return findings, nil
}

func workflowKindExpr(expr ast.Expr, imports map[string]string) bool {
	if literal, ok := expr.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		value, err := strconv.Unquote(literal.Value)
		return err == nil && (value == "workflow_start_declined" || value == "workflow_start_not_implemented" || value == "workflow_start_unavailable" || value == "workflow_start_task_not_found")
	}
	selector, ok := expr.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	alias, ok := selector.X.(*ast.Ident)
	return ok && imports[alias.Name] == "wefthq.dev/weft/core/plugin/daemonproto" && strings.HasPrefix(selector.Sel.Name, "ErrorKindWorkflowStart")
}

func TestWorkflowStartStateClassifierOwner(t *testing.T) {
	root, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(root, "go.work")); err == nil {
			break
		}
		parent := filepath.Dir(root)
		if parent == root {
			t.Fatal("workspace root not found")
		}
		root = parent
	}
	findings, err := scanWorkflowClassifiers(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range findings {
		t.Error(finding)
	}
}

func TestWorkflowStartStateClassifierOwnerMutations(t *testing.T) {
	for _, tc := range []struct {
		name, source string
		bad          bool
	}{
		{"emitter", `func emit() { _ = p.ErrorWithKind("DECLINED", "message", p.ErrorKindWorkflowStartDeclined) }`, false},
		{"duplicate", `func ClassifyWorkflowStartStateError() {}`, true},
		{"renamed", `func other() p.WorkflowStartStateOutcome { return 0 }`, true},
		{"kind", `func other() { if kind == p.ErrorKindWorkflowStartDeclined {} }`, true},
		{"literal", `func other() { switch kind { case "workflow_start_unavailable": } }`, true},
		{"typed", `func other() { var failure *p.WorkflowStartUnavailableError; errors.As(err, &failure) }`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			for path, source := range map[string]string{
				workflowClassifierOwner:    "package dispatch\nfunc ClassifyWorkflowStartStateError() {}",
				"internal/mcp/injected.go": "//go:build disabled\n\npackage mcp\nimport p \"wefthq.dev/weft/core/plugin/daemonproto\"\n" + tc.source,
			} {
				name := filepath.Join(root, path)
				if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(name, []byte(source), 0600); err != nil {
					t.Fatal(err)
				}
			}
			findings, err := scanWorkflowClassifiers(root)
			if err != nil {
				t.Fatal(err)
			}
			if (len(findings) != 0) != tc.bad {
				t.Fatalf("findings=%v bad=%v", findings, tc.bad)
			}
			if tc.bad && !strings.Contains(strings.Join(findings, "\n"), "internal/mcp/injected.go") {
				t.Fatal("guard failed without naming the injected file")
			}
		})
	}
	root := t.TempDir()
	if _, err := scanWorkflowClassifiers(filepath.Join(root, "absent")); err == nil {
		t.Fatal("missing tree passed")
	}
	if err := os.WriteFile(filepath.Join(root, "bad.go"), []byte("invalid Go"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := scanWorkflowClassifiers(root); err == nil {
		t.Fatal("parse failure passed")
	}
}
