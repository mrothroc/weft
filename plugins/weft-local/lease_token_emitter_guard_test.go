package weftlocal

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// In weft-local the lease token IS the pool queue row id, and the lease
// contract treats it as a bearer that is never logged
// (docs/architecture/worker-lease-lifecycle.md § 1). Emitters therefore carry
// worker.LeaseID, the public fingerprint, plus task_id. This guard fails when
// a log call, an error or message constructor, or a refusal Details entry in
// weft-local or core is handed the token, a field known to equal it, or a key
// that names it.
//
// It is shape-based (go/parser, no type checking), like the repository's other
// source guards: it catches the known shapes, and the runtime test
// (TestLeaseTokenAbsentFromOutwardSurfaces) checks the real paths byte-wise.

// Fields and identifiers that hold the weft-local lease token value.
var leaseTokenCarriers = map[string]bool{"Token": true, "LeaseToken": true, "QueueID": true, "queueRowID": true}

// Values that carry a whole lease reference, which a formatter would print
// including its token: any .Lease, and a .Ref whose base names a lease
// (lease.Ref, p.lease.Ref). An unrelated .Ref (a review finding's) is not one.
func isLeaseRefCarrier(selector *ast.SelectorExpr) bool {
	switch selector.Sel.Name {
	case "Lease":
		return true
	case "Ref":
		var base string
		switch x := selector.X.(type) {
		case *ast.Ident:
			base = x.Name
		case *ast.SelectorExpr:
			base = x.Sel.Name
		}
		return strings.Contains(strings.ToLower(base), "lease")
	}
	return false
}

// Keys that name the token on an outward surface.
var leaseTokenKeys = map[string]bool{"token": true, "lease_token": true, "queue_id": true, "queue_row_id": true, "lease_queue_row_id": true}

var slogFuncs = map[string]bool{
	"Debug": true, "Info": true, "Warn": true, "Error": true,
	"DebugContext": true, "InfoContext": true, "WarnContext": true, "ErrorContext": true,
	"Log": true, "LogAttrs": true, "String": true, "Any": true, "Group": true,
}

var loggerMethods = map[string]bool{
	"Debug": true, "Info": true, "Warn": true, "Error": true,
	"DebugContext": true, "InfoContext": true, "WarnContext": true, "ErrorContext": true,
	"Log": true, "LogAttrs": true,
}

var formatFuncs = map[string]map[string]bool{
	"fmt":    {"Errorf": true, "Sprintf": true, "Sprint": true, "Sprintln": true},
	"errors": {"New": true},
}

// leaseTokenEmitterAllowlist names file:function sites that legitimately
// handle the token inside a sink-shaped call, each with its reason.
var leaseTokenEmitterAllowlist = map[string]string{
	"core/worker/loop_lease_loss.go:LeaseID":                  "computes the public sha256 fingerprint of the token; the Sprintf result is hashed, never emitted",
	"core/plugin/daemonproto/lease_loss.go:LeaseLossError":    "private worker-channel echo: DecodeLeaseLossError decodes Details[\"lease\"] and fences it against the captured binding; ProtocolError.Error() never formats Details",
	"plugins/weft-local/internal/storage/queue_read.go:Error": "the queue read API's own data error; that API returns the row id as the documented authenticated local operator exception (worker-lease-lifecycle.md § 1)",
}

func TestLeaseTokenNeverReachesAnEmitter(t *testing.T) {
	t.Parallel()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller could not locate test file")
	}
	pluginRoot := filepath.Dir(thisFile)
	repoRoot := filepath.Clean(filepath.Join(pluginRoot, "..", ".."))
	findings, files, sinks := scanLeaseTokenEmitters(t, repoRoot, []string{"plugins/weft-local", "core"})
	if files == 0 || sinks == 0 {
		t.Fatalf("lease token emitter guard inspected %d files and %d sink calls; a guard that inspects nothing proves nothing", files, sinks)
	}
	t.Logf("inspected %d files and %d sink calls", files, sinks)
	for _, finding := range findings {
		t.Error(finding)
	}
}

func scanLeaseTokenEmitters(t *testing.T, repoRoot string, dirs []string) (findings []string, files, sinks int) {
	t.Helper()
	used := map[string]bool{}
	fset := token.NewFileSet()
	confined, err := os.OpenRoot(repoRoot)
	if err != nil {
		t.Fatalf("open repository root: %v", err)
	}
	defer func() { _ = confined.Close() }()
	sources := confined.FS()
	for _, dir := range dirs {
		err := fs.WalkDir(sources, dir, func(rel string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				switch entry.Name() {
				case "testdata", "testutil", "vendor", "staged":
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
				return nil
			}
			source, err := fs.ReadFile(sources, rel)
			if err != nil {
				return err
			}
			file, err := parser.ParseFile(fset, rel, source, 0)
			if err != nil {
				return err
			}
			files++
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				site := rel + ":" + fn.Name.Name
				var siteFindings []string
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					switch n := node.(type) {
					case *ast.CallExpr:
						if !isLeaseTokenSink(n) {
							return true
						}
						sinks++
						for _, arg := range n.Args {
							if why := leaseTokenArgument(arg); why != "" {
								siteFindings = append(siteFindings, fset.Position(arg.Pos()).String()+": "+why)
							}
						}
					case *ast.AssignStmt:
						for _, lhs := range n.Lhs {
							index, ok := lhs.(*ast.IndexExpr)
							if !ok || !isDetailsMap(index.X) {
								continue
							}
							sinks++
							if why := leaseTokenKey(index.Index); why != "" {
								siteFindings = append(siteFindings, fset.Position(index.Pos()).String()+": Details "+why)
							}
							for _, rhs := range n.Rhs {
								if why := leaseTokenValue(rhs); why != "" {
									siteFindings = append(siteFindings, fset.Position(rhs.Pos()).String()+": Details value "+why)
								}
							}
						}
					case *ast.KeyValueExpr:
						if ident, ok := n.Key.(*ast.Ident); ok && ident.Name == "Details" {
							if literal, ok := n.Value.(*ast.CompositeLit); ok {
								sinks++
								for _, element := range literal.Elts {
									if kv, ok := element.(*ast.KeyValueExpr); ok {
										if why := leaseTokenKey(kv.Key); why != "" {
											siteFindings = append(siteFindings, fset.Position(kv.Pos()).String()+": Details "+why)
										}
										if why := leaseTokenValue(kv.Value); why != "" {
											siteFindings = append(siteFindings, fset.Position(kv.Pos()).String()+": Details value "+why)
										}
									}
								}
							}
						}
					}
					return true
				})
				if len(siteFindings) == 0 {
					continue
				}
				if _, allowed := leaseTokenEmitterAllowlist[site]; allowed {
					used[site] = true
					continue
				}
				for _, finding := range siteFindings {
					findings = append(findings, site+": "+finding)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", dir, err)
		}
	}
	for site := range leaseTokenEmitterAllowlist {
		if !used[site] {
			findings = append(findings, site+": allowlist entry matches no emitter; remove it")
		}
	}
	sort.Strings(findings)
	return findings, files, sinks
}

func isLeaseTokenSink(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || len(call.Args) == 0 {
		return false
	}
	if pkg, ok := selector.X.(*ast.Ident); ok {
		if pkg.Name == "slog" {
			return slogFuncs[selector.Sel.Name]
		}
		if funcs, ok := formatFuncs[pkg.Name]; ok {
			return funcs[selector.Sel.Name]
		}
	}
	return loggerMethods[selector.Sel.Name]
}

func isDetailsMap(expr ast.Expr) bool {
	selector, ok := expr.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "Details"
}

// leaseTokenArgument reports a sink argument that is a forbidden key or that
// carries the token.
func leaseTokenArgument(arg ast.Expr) string {
	if why := leaseTokenKey(arg); why != "" {
		return why
	}
	return leaseTokenValue(arg)
}

func leaseTokenKey(expr ast.Expr) string {
	literal, ok := expr.(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return ""
	}
	key, err := strconv.Unquote(literal.Value)
	if err != nil || !leaseTokenKeys[key] {
		return ""
	}
	return "key " + strconv.Quote(key) + " names the lease token; emit \"lease_id\" (worker.LeaseID) instead"
}

func leaseTokenValue(expr ast.Expr) string {
	if selector, ok := ast.Unparen(expr).(*ast.SelectorExpr); ok && isLeaseRefCarrier(selector) {
		return "passes a whole lease reference (." + selector.Sel.Name + "), which formats its token"
	}
	var why string
	ast.Inspect(expr, func(node ast.Node) bool {
		if why != "" {
			return false
		}
		switch n := node.(type) {
		case *ast.SelectorExpr:
			if leaseTokenCarriers[n.Sel.Name] {
				why = "carries the lease token (." + n.Sel.Name + ")"
			}
		case *ast.Ident:
			if leaseTokenCarriers[n.Name] {
				why = "carries the lease token (" + n.Name + ")"
			}
		case *ast.FuncLit:
			return false
		}
		return true
	})
	return why
}
