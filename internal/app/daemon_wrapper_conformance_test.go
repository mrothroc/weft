package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Follow the export-data/type-checker pattern in
// tools/verify-module-selfcontained/run_binding_guard_test.go. Checking the
// asserted method set, rather than a list of capability names, detects new ports.
func TestDaemonBindingWrapperConformance(t *testing.T) {
	const prefix = "wefthq.dev/weft/"
	type packageInfo struct {
		ImportPath, Dir, Export string
		GoFiles                 []string
	}
	cmd := exec.CommandContext(t.Context(), "go", "list", "-deps", "-export", "-json", "./internal/...")
	cmd.Dir = filepath.Join("..", "..")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("package metadata: %v\n%s", err, stderr.String())
	}
	var pkgs []packageInfo
	exports := map[string]string{}
	dec := json.NewDecoder(bytes.NewReader(raw))
	for {
		var p packageInfo
		err := dec.Decode(&p)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		pkgs = append(pkgs, p)
		exports[p.ImportPath] = p.Export
	}
	fs := token.NewFileSet()
	imp := importer.ForCompiler(fs, "gc", func(path string) (io.ReadCloser, error) {
		if exports[path] == "" {
			return nil, fmt.Errorf("missing exports: %s", path)
		}
		return os.Open(exports[path])
	})
	checkedPackages := map[string]*types.Package{}
	type checkedSource struct {
		files []*ast.File
		info  *types.Info
	}
	var sources []checkedSource
	for _, p := range pkgs {
		if !strings.HasPrefix(p.ImportPath, prefix+"internal/") {
			continue
		}
		var files []*ast.File
		for _, name := range p.GoFiles {
			file, err := parser.ParseFile(fs, filepath.Join(p.Dir, name), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			files = append(files, file)
		}
		if len(files) == 0 {
			continue
		}
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
		cfg := types.Config{Importer: daemonWrapperImporter{checkedPackages, imp}}
		checked, err := cfg.Check(p.ImportPath, fs, files, info)
		if err != nil {
			t.Fatalf("check %s: %v", p.ImportPath, err)
		}
		checkedPackages[p.ImportPath] = checked
		sources = append(sources, checkedSource{files, info})
	}
	app := checkedPackages[prefix+"internal/app"]
	if app == nil {
		t.Fatal("missing app package")
	}
	wrappers := map[string][]types.Type{}
	add := func(port string, names ...string) {
		for _, name := range names {
			obj := app.Scope().Lookup(name)
			if obj == nil {
				t.Fatalf("missing wrapper %s", name)
			}
			wrappers[port] = append(wrappers[port], types.NewPointer(obj.Type()))
		}
	}
	add(prefix+"internal/daemon/dispatch.TaskEnqueuer", "guardedDaemonEnqueuer")
	for _, port := range []string{"RunContractProvider", "ExecutionContractProvider", "LifecycleContractProvider", "SubmissionDedupProvider", "GuardedProvider", "PoolAdmissionChecker", "PoolOptionsResolver", "SchedulerDispatchTransferer", "SchedulerBackend"} {
		add(prefix+"internal/daemon/dispatch."+port, "guardedDaemonEnqueuer")
	}
	add(prefix+"internal/daemon/dispatch.RemoteSettlementProvider", "guardedRemoteEscalations")

	add(prefix+"internal/daemon/escalation.EscalationProvider", "guardedEscalations", "guardedRemoteEscalations")
	add(prefix+"internal/mcp.WorkerLister", "guardedWorkerLister")
	add(prefix+"internal/daemon/dispatch.DispatchLifecycle", "guardedDispatchLifecycle")
	// Backends return through concrete checked wrappers in dispatch; load them
	// from the same importer so identity and method signatures remain exact.
	dispatchPkg := checkedPackages[prefix+"internal/daemon/dispatch"]
	if dispatchPkg == nil {
		t.Fatal("missing dispatch package")
	}
	for port, name := range map[string]string{"DispatchLifecycleBackend": "checkedLifecycleBackend", "DispatchSettlementBackend": "boundSettlementBackend"} {
		obj := dispatchPkg.Scope().Lookup(name)
		if obj == nil {
			t.Fatal(name)
		}
		wrappers[prefix+"core/plugin/daemonproto."+port] = []types.Type{types.NewPointer(obj.Type())}
	}
	scanned, assertions := 0, 0
	for _, source := range sources {
		files, info := source.files, source.info
		scanned++
		for _, file := range files {
			ast.Inspect(file, func(n ast.Node) bool {
				a, ok := n.(*ast.TypeAssertExpr)
				if !ok || a.Type == nil {
					return true
				}
				source := a.X
				// A conversion through any must not hide the original binding port.
				if call, ok := source.(*ast.CallExpr); ok && len(call.Args) == 1 && info.Types[call.Fun].IsType() {
					source = call.Args[0]
				}
				ports := wrappers[types.TypeString(types.Unalias(info.TypeOf(source)), func(p *types.Package) string { return p.Path() })]
				if len(ports) == 0 {
					return true
				}
				target, ok := info.TypeOf(a.Type).Underlying().(*types.Interface)
				if !ok {
					t.Errorf("%s: concrete upgrade on binding port requires explicit review", fs.Position(a.Pos()))
					return true
				}
				assertions++
				// Remote settlement is deliberately present only on the remote wrapper;
				// local escalation settlement uses AtomicResolver instead.
				if types.TypeString(info.TypeOf(a.Type), func(p *types.Package) string { return p.Path() }) == prefix+"internal/daemon/dispatch.RemoteSettlementProvider" {
					ports = ports[1:]
				}
				for _, wrapper := range ports {
					if problem := daemonWrapperMissing(wrapper, target); problem != "" {
						t.Errorf("%s: %s", fs.Position(a.Pos()), problem)
					}
				}
				t.Logf("FORWARDED %s: %s", fs.Position(a.Pos()), info.TypeOf(a.Type))
				return true
			})
		}
	}
	if scanned < 50 || assertions < 15 {
		t.Fatalf("narrowed census: packages=%d assertions=%d", scanned, assertions)
	}
	t.Logf("checked %d production packages; %d binding upgrades", scanned, assertions)
	t.Run("future_capability_is_hidden", func(t *testing.T) {
		future := types.NewInterfaceType([]*types.Func{types.NewFunc(token.NoPos, nil, "FutureBindingCapability", types.NewSignatureType(nil, nil, nil, types.NewTuple(), types.NewTuple(), false))}, nil).Complete()
		for _, ports := range wrappers {
			for _, wrapper := range ports {
				if daemonWrapperMissing(wrapper, future) == "" {
					t.Fatalf("future hidden capability accepted on %s", wrapper)
				}
			}
		}
	})
	t.Run("removed_forwarder_is_hidden", func(t *testing.T) {
		obj := dispatchPkg.Scope().Lookup("SchedulerBackend")
		target := obj.Type().Underlying().(*types.Interface)
		// Model the pre-forwarding wrapper: its base port has SubmitTask only.
		base := dispatchPkg.Scope().Lookup("TaskEnqueuer").Type()
		if problem := daemonWrapperMissing(base, target); problem == "" {
			t.Fatal("base port accepted without scheduler forwarding")
		}
	})
}

func daemonWrapperMissing(wrapper types.Type, target *types.Interface) string {
	if method, wrong := types.MissingMethod(wrapper, target, true); method != nil {
		return fmt.Sprintf("%s hides %s (wrong signature=%t)", wrapper, method.Name(), wrong)
	}
	return ""
}

type daemonWrapperImporter struct {
	checked  map[string]*types.Package
	fallback types.Importer
}

func (i daemonWrapperImporter) Import(path string) (*types.Package, error) {
	if p := i.checked[path]; p != nil {
		return p, nil
	}
	return i.fallback.Import(path)
}
