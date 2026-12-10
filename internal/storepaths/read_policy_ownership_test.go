package storepaths

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const readPolicyOwner = "internal/storepaths/read_policy.go"

type policyCall struct {
	file, function, call string
}

var readPolicySites = []policyCall{
	{"internal/app/storage_read_guard.go", "prepareStoreReadPolicy", "storepaths.EvaluateRead"},
	{"internal/app/storage_read_guard.go", "prepareStorageReadiness", "storepaths.EvaluateRead"},
	{"internal/cli/daemon_runtime.go", "loadDaemonSchedulerPlugins", "storepaths.EvaluateRead"},
	{"internal/cli/daemon_worker.go", "loadWorkerPlugins", "storepaths.EvaluateRead"},
	{"internal/plugin/store_read_policy.go", "PrepareSelectedStoreReadPolicy", "storepaths.EvaluateRead"},
	{"internal/cli/auth.go", "initAuthApp", "prepareAuthStoreReadPolicy"},
	{"internal/cli/auth.go", "prepareAuthStoreReadPolicy", "plugin.PrepareSelectedStoreReadPolicy"},
	{"internal/cli/workspace.go", "resolveWorkspacePlugins", "plugin.PrepareSelectedStoreReadPolicy"},
	{"internal/cli/daemon_plugin_oneshot.go", "newOneShotDaemonRouterImpl", "plugin.PrepareSelectedStoreReadPolicy"},
	{"cmd/weft-local/main.go", "childInvocation.runWithTrace", "weftlocal.New"},
	{"plugins/weft-local/plugin.go", "New", "newLazyStore"},
	{"plugins/weft-local/lazy_store.go", "newLazyStore", "storeinit.GuardSelectedStoreOpen"},
	{"plugins/weft-local/lazy_store.go", "lazyStore.resolveRead", "l.handle.ResolveRead"},
	{"plugins/weft-local/lazy_store.go", "lazyStore.WithReadTx", "l.resolveRead"},
	{"plugins/weft-local/internal/storeinit/lazy.go", "LazyHandle.observeRead", "storepaths.EvaluateRead"},
	{"plugins/weft-local/internal/storeinit/open.go", "GuardSelectedStoreOpen", "storepaths.EvaluateRead"},
	{"plugins/weft-local/internal/storeinit/open.go", "recheckStoreOpenError", "storepaths.EvaluateRead"},
	{"plugins/weft-local/embeddedstorage/storage_sqlite.go", "OpenSQLiteStore", "storeinit.GuardSelectedStoreOpen"},
	{"plugins/weft-local/embeddedstorage/storage_sqlite.go", "OpenAndRegisterSQLiteStorage", "OpenSQLiteStore"},
	{"plugins/weft-local/embeddedstorage/storage_sqlite.go", "RegisterLazySQLiteStorage", "storeinit.GuardSelectedStoreOpen"},
	{"plugins/weft-local/embeddedstorage/storage_sqlite.go", "RegisterLazySQLiteStorage", "ResolveRead"},
	{"plugins/weft-local/sqlitestore/sqlitestore.go", "New", "storeinit.GuardSelectedStoreOpen"},
	{"plugins/weft-local/daemon.go", "Plugin.registerDaemonHandlers", "p.sqliteDBReadContext"},
	{"plugins/weft-local/handlers_project_unassigned.go", "lazyStore.ReportUnassigned", "l.resolveRead"},
	{"plugins/weft-local/daemoncap.go", "DaemonCapabilities.NewCostAggregatorContext", "c.p.sqliteDBReadContext"},
	{"plugins/weft-local/pluginserver/bridge_daemon_cost.go", "newCostBackendContext", "NewCostAggregatorContext"},
	{"plugins/weft-local/daemoncap.go", "DaemonCapabilities.NewTaskLeaser", "c.p.sqliteDB"},
	{"plugins/weft-local/pluginserver/bridge_daemon_worker.go", "RegisterDaemonWorkerHandlers", "handleReadWorkerList"},
	{"plugins/weft-local/pluginserver/bridge_daemon_worker.go", "RegisterDaemonWorkerHandlers", "handleReadWorkerLiveness"},
	{"plugins/weft-local/pluginserver/bridge_daemon_worker.go", "lazyDaemonWorkerBackend.handleReadWorkerList", "l.admitStoreRead"},
	{"plugins/weft-local/pluginserver/bridge_daemon_worker.go", "lazyDaemonWorkerBackend.handleReadWorkerLiveness", "l.admitStoreRead"},
}

var extraPolicyFiles = []string{
	"internal/cli/daemon_store_read_policy.go",
}

var policyImports = map[string]string{
	"wefthq.dev/weft/internal/storepaths":                   "storepaths",
	"wefthq.dev/weft/internal/plugin":                       "plugin",
	"wefthq.dev/weft/plugins/weft-local":                    "weftlocal",
	"wefthq.dev/weft/plugins/weft-local/internal/storeinit": "storeinit",
}

func readPolicyFiles() []string {
	files := append([]string{readPolicyOwner}, extraPolicyFiles...)
	for _, site := range readPolicySites {
		files = append(files, site.file)
	}
	slices.Sort(files)
	return slices.Compact(files)
}

func readPolicySelector(node ast.Expr) string {
	switch n := node.(type) {
	case *ast.Ident:
		return n.Name
	case *ast.SelectorExpr:
		return readPolicySelector(n.X) + "." + n.Sel.Name
	case *ast.StarExpr:
		return readPolicySelector(n.X)
	}
	return ""
}

func policyFunctionName(fn *ast.FuncDecl) string {
	if fn.Recv == nil {
		return fn.Name.Name
	}
	return readPolicySelector(fn.Recv.List[0].Type) + "." + fn.Name.Name
}

func readPolicyCall(file *ast.File, site policyCall) *ast.CallExpr {
	imports := make(map[string]string)
	for _, imp := range file.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		if canonical, ok := policyImports[path]; ok {
			alias := canonical
			if imp.Name != nil {
				alias = imp.Name.Name
			}
			imports[alias] = canonical
		}
	}
	first, _, qualified := strings.Cut(site.call, ".")
	packageCall := qualified && slices.Contains([]string{"plugin", "storeinit", "storepaths", "weftlocal"}, first)
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || policyFunctionName(fn) != site.function {
			continue
		}
		var found *ast.CallExpr
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || found != nil {
				return found == nil
			}
			name := readPolicySelector(call.Fun)
			if packageCall {
				qualifier, member, _ := strings.Cut(name, ".")
				if imports[qualifier] == first && first+"."+member == site.call {
					found = call
				}
			} else if name == site.call || !qualified && strings.HasSuffix(name, "."+site.call) {
				found = call
			}
			return found == nil
		})
		return found
	}
	return nil
}

// scanReadPolicyOwnership pins nominated imported calls and downstream edges.
// Runtime tests prove what the calls do and when each route invokes them.
func scanReadPolicyOwnership(root string) error {
	guarded := readPolicyFiles()
	parsed := make(map[string]*ast.File)
	ownerSymbols := make(map[string]bool)
	inspect := func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if ok && (fn.Name.Name == "canonicalStorePath" || fn.Name.Name == "normalizeStorePath") {
				if rel != readPolicyOwner {
					return fmt.Errorf("copied discriminator %s in %s", fn.Name.Name, rel)
				}
				ownerSymbols[fn.Name.Name] = true
			}
		}
		if rel == readPolicyOwner || !slices.Contains(guarded, rel) {
			return nil
		}
		parsed[rel] = file
		var forbidden string
		ast.Inspect(file, func(node ast.Node) bool {
			if sel, ok := node.(*ast.SelectorExpr); ok {
				switch sel.Sel.Name {
				case "Lstat", "Readlink", "EvalSymlinks", "IsRegular":
					forbidden = sel.Sel.Name
				}
			}
			return forbidden == ""
		})
		if forbidden != "" {
			return fmt.Errorf("copied path primitive %s in %s", forbidden, rel)
		}
		return nil
	}
	if err := filepath.WalkDir(filepath.Join(root, "internal"), inspect); err != nil {
		return err
	}
	for _, path := range guarded {
		if !strings.HasPrefix(path, "internal/") {
			if err := filepath.WalkDir(filepath.Join(root, path), inspect); err != nil {
				return err
			}
		}
	}
	for _, name := range []string{"canonicalStorePath", "normalizeStorePath"} {
		if !ownerSymbols[name] {
			return fmt.Errorf("missing policy owner %s", name)
		}
	}
	for _, site := range readPolicySites {
		if file := parsed[site.file]; file == nil || readPolicyCall(file, site) == nil {
			return missingReadPolicyCall(site)
		}
	}
	return nil
}

func missingReadPolicyCall(site policyCall) error {
	return fmt.Errorf("missing %s in %s:%s", site.call, site.file, site.function)
}

func TestReadPolicyCallSitesAndCopiedDiscriminator(t *testing.T) {
	if err := scanReadPolicyOwnership("../.."); err != nil {
		t.Fatal(err)
	}
}

func TestReadPolicyOwnershipNegativeControls(t *testing.T) {
	const root = "../.."
	// Test a valid baseline before applying any fixture edit so a different
	// missing edge cannot masquerade as a successful negative control.
	if err := scanReadPolicyOwnership(root); err != nil {
		t.Fatalf("unmodified ownership baseline: %v", err)
	}
	for _, nominated := range readPolicySites {
		t.Run(nominated.function+"/"+nominated.call, func(t *testing.T) {
			runReadPolicyControl(t, root, nominated.file, missingReadPolicyCall(nominated).Error(), func(src []byte) []byte {
				fset := token.NewFileSet()
				file, err := parser.ParseFile(fset, nominated.file, src, 0)
				if err != nil {
					t.Fatal(err)
				}
				call := readPolicyCall(file, nominated)
				if call == nil {
					t.Fatal("fixture call missing")
				}
				offset := fset.Position(call.Fun.End()).Offset
				return slices.Insert(src, offset, []byte("Bypassed")...)
			})
		})
	}
	t.Run("alias-positive", func(t *testing.T) {
		runReadPolicyControl(t, root, "internal/cli/daemon_runtime.go", "", func(src []byte) []byte {
			renamed := strings.ReplaceAll(string(src), "storepaths.", "policyowner.")
			return []byte(strings.Replace(renamed, `"wefthq.dev/weft/internal/storepaths"`, `policyowner "wefthq.dev/weft/internal/storepaths"`, 1))
		})
	})
	for _, tc := range []struct{ name, file, extra, want string }{
		{"copied-plugin-discriminator", "plugins/weft-local/lazy_store.go", "func canonicalStorePath() {}", "copied discriminator"},
		{"copied-decoder-marker-check", "internal/plugin/store_read_policy.go", "func copiedPolicy() { info.Mode().IsRegular() }", "copied path primitive"},
		{"copied-discriminator", "internal/cli/daemon_store_read_policy.go", "func canonicalStorePath() {}", "copied discriminator"},
		{"copied-app-normalizer", "internal/app/storage_read_guard.go", "func normalizeStorePath() {}", "copied discriminator"},
		{"copied-primitive", "internal/cli/daemon_store_read_policy.go", `func copiedPolicy() { filepath.EvalSymlinks("x") }`, "copied path primitive"},
		{"copied-embedded-marker-check", "plugins/weft-local/embeddedstorage/storage_sqlite.go", "func copiedPolicy() { info.Mode().IsRegular() }", "copied path primitive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runReadPolicyControl(t, root, tc.file, tc.want, func(src []byte) []byte {
				return append(src, "\n"+tc.extra+"\n"...)
			})
		})
	}
}

func runReadPolicyControl(t *testing.T, root, target, want string, mutate func([]byte) []byte) {
	t.Helper()
	temp := t.TempDir()
	fixture, err := os.OpenRoot(temp)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := fixture.Close(); err != nil {
			t.Error(err)
		}
	})
	for _, file := range readPolicyFiles() {
		data, err := os.ReadFile(filepath.Join(root, file))
		if err != nil {
			t.Fatal(err)
		}
		if file == target {
			data = mutate(data)
		}
		if err := fixture.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := fixture.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	err = scanReadPolicyOwnership(temp)
	if want == "" {
		if err != nil {
			t.Fatal(err)
		}
	} else if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("control not detected: want %q got %v", want, err)
	} else {
		t.Logf("detected: %v", err)
	}
}
