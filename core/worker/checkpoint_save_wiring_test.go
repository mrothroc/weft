package worker

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// This guard scans direct calls in every non-test core Go file, independent of
// build tags. It does not detect indirect calls through assigned function values.
func TestCoreDirectCheckpointSavesUseRecoveryHelper(t *testing.T) {
	root := filepath.Clean("..")
	fset := token.NewFileSet()
	render := func(node ast.Node) string {
		var out bytes.Buffer
		if err := format.Node(&out, fset, node); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	// Exempt exact functions, never their containing files.
	allowed := map[string]string{
		"executor/checkpoint_shared.go:SaveWorkspaceCheckpointMetered": "shared helper marks recovery pending before the metered save",
		"worker/loop_resume.go:*WorkerLoop.saveResumeProgress":         "startup resume updates an existing checkpoint and owns no runner recovery state",
	}
	runners := map[string]int{
		"executor/runtime_checkpoint.go:*RunnerRuntime.saveCheckpoint":          0,
		"executor/runtime_gate_retry.go:*RunnerRuntime.saveGateRetryCheckpoint": 0,
		"worker/workflow_checkpoint.go:*WorkflowRunner.saveWorkflowCheckpoint":  0,
	}
	declarations, direct := map[string]int{}, map[string]int{}
	files := 0
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		files++
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		aliases := map[string]bool{}
		unqualified := file.Name.Name == "executor"
		for _, imp := range file.Imports {
			importPath, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			if importPath != "wefthq.dev/weft/core/executor" {
				continue
			}
			alias := "executor"
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			if alias == "." {
				unqualified = true
			} else {
				aliases[alias] = true
			}
		}
		callee := func(expr ast.Expr) string {
			switch fn := expr.(type) {
			case *ast.Ident:
				if unqualified {
					return fn.Name
				}
			case *ast.SelectorExpr:
				if pkg, ok := fn.X.(*ast.Ident); ok && aliases[pkg.Name] {
					return fn.Sel.Name
				}
			}
			return ""
		}
		for _, decl := range file.Decls {
			owner := "<package>"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				owner = fn.Name.Name
				if fn.Recv != nil {
					owner = render(fn.Recv.List[0].Type) + "." + owner
				}
			}
			site := rel + ":" + owner
			declarations[site]++
			ast.Inspect(decl, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch callee(call.Fun) {
				case "SaveCheckpointMetered":
					direct[site]++
					if _, ok := allowed[site]; !ok {
						t.Errorf("%s: direct SaveCheckpointMetered call in %s must use SaveWorkspaceCheckpointMetered", fset.Position(call.Pos()), site)
					}
				case "SaveWorkspaceCheckpointMetered":
					if _, ok := runners[site]; ok {
						runners[site]++
					}
				}
				return true
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(fmt.Errorf("scan non-test core source: %w", err))
	}
	if files == 0 {
		t.Fatal("no core source files scanned")
	}
	for site, reason := range allowed {
		if declarations[site] != 1 || direct[site] != 1 {
			t.Errorf("%s (%s): declarations=%d direct calls=%d, want one each", site, reason, declarations[site], direct[site])
		}
	}
	for site, count := range runners {
		if declarations[site] != 1 || count != 1 {
			t.Errorf("%s: declarations=%d recovery helper calls=%d, want one each", site, declarations[site], count)
		}
	}
}
