package executor

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/modfile"
	"wefthq.dev/weft/core/execproc"
)

func TestOwnedTimeoutSourceDistinguishesEqualDurations(t *testing.T) {
	var arms []execproc.TimeoutArm
	renewal, escalation := make(chan struct{}), make(chan struct{})
	type authorityKey struct{}
	parent, cancel := context.WithCancel(context.WithValue(t.Context(), authorityKey{}, "request"))
	ctx := execproc.WithTimeoutSource(parent, func(time.Duration) <-chan struct{} {
		t.Fatal("owned lookup fell back to the duration-only source")
		return nil
	}, func(arm execproc.TimeoutArm) <-chan struct{} {
		arms = append(arms, arm)
		switch arm.Owner {
		case "renewal":
			return renewal
		case "term-grace":
			return escalation
		default:
			t.Fatalf("unexpected owner: %q", arm.Owner)
			return nil
		}
	})
	a := execproc.TimeoutSourceFromContext(ctx, "renewal")(time.Second)
	b := execproc.TimeoutSourceFromContext(ctx, "term-grace")(time.Second)
	close(escalation)
	select {
	case <-b:
	default:
		t.Fatal("TERM grace did not receive its signal")
	}
	select {
	case <-a:
		t.Fatal("TERM grace fired renewal")
	default:
	}
	if len(arms) != 2 || arms[0] != (execproc.TimeoutArm{Owner: "renewal", Duration: time.Second}) ||
		arms[1] != (execproc.TimeoutArm{Owner: "term-grace", Duration: time.Second}) {
		t.Fatalf("unexpected arms: %+v", arms)
	}
	detached := execproc.OwnedTimeoutSourceContext(context.Background(), ctx, "term-grace")
	cancel()
	if detached.Err() != nil || detached.Value(authorityKey{}) != nil ||
		execproc.TimeoutSourceFromContext(detached) != nil || execproc.TimeoutSourceFromContext(detached, "renewal") != nil ||
		execproc.TimeoutSourceFromContext(detached, "term-grace") == nil {
		t.Fatal("context transfer carried unintended authority or dropped its approved owner")
	}
}

type timeoutOwnerSite struct{ path, function, owner string }

var timeoutOwnerSites = []timeoutOwnerSite{
	{"core/execproc/termination.go", "newTerminationController", "term-grace"},
	{"core/executor/execution_launch_timer.go", "armExecutionAttempt", "launch-attempt"},
	{"core/executor/execution_timeout.go", "ExecutionAttemptContext", "launch-attempt"},
	{"core/executor/workspace_snapshot.go", "snapshotBeforeDisposition", "uncommitted-snapshot"},
	{"core/worker/loop.go", "Run", "worker-heartbeat"},
	{"core/worker/run_once_renewal.go", "runRenewalCadenceWithTicker", "worker-renewal-tick"},
	{"core/worker/lease_renewal.go", "newRenewalController", "worker-watchdog"},
	{"internal/executor/cliexec/cliexec.go", "Run", "cli-attempt"},
	{"internal/daemon/dispatch/preparation.go", "prepareAttempt", "dispatch-preparation"},
	{"internal/daemon/dispatch/scheduler_pass.go", "ReconcileScheduler", "dispatch-reconcile"},
	{"internal/daemon/dispatch/scheduler_cleanup.go", "schedulerCleanupContext", "dispatch-detached-cleanup"},
	{"internal/daemon/dispatch/scheduler_cleanup.go", "NewSchedulerInvocationContext", "dispatch-shutdown-drain"},
	{"internal/sqliteguard/snapshot.go", "withSourceModeEffect", "sqlite-wal-retry"},
	{"plugins/weft-local/internal/storage/sqlite/sqlite.go", "walOpenContext", "sqlite-wal-open"},
}

func TestNoProductionTimeoutSourceInstallation(t *testing.T) {
	walkWorkspaceProductionFiles(t, checkTimeoutSourceFile)
}

// timeoutCauseOwner is the context wrapper that turns an expiry cause into
// DeadlineExceeded. A second wrapper keeps working while the owner's cause or
// teardown handling moves on without it.
const timeoutCauseOwner = "core/execproc/execproc.go: timeoutCauseContext.Err"

// timeoutCauseKnownCopies are the wrappers that predate this guard, each with
// what execproc.TimeoutContext and DeadlineContext cannot yet express for it.
// The list only shrinks: a copy that moves onto the owner must be removed here.
var timeoutCauseKnownCopies = map[string]string{
	"core/executor/execution_launch_timer.go: launchAttemptContext.Err": "its timer is armed after the context is built and can be disarmed",
	"core/worker/lease_renewal.go: controlledRenewalDeadline.Err":       "one watchdog epoch expires every open request context",
}

func TestTimeoutCauseContextHasOneOwner(t *testing.T) {
	seen := make(map[string]int)
	walkWorkspaceProductionFiles(t, func(t *testing.T, filename, rel string) {
		for _, found := range timeoutCauseMappings(t, filename, rel) {
			seen[found]++
			if found != timeoutCauseOwner && timeoutCauseKnownCopies[found] == "" {
				t.Errorf("%s re-implements the timeout-cause context; use execproc.TimeoutContext or execproc.DeadlineContext", found)
			}
		}
	})
	if seen[timeoutCauseOwner] != 1 {
		t.Fatalf("found %d declarations of %s, want one: the scan no longer recognizes the owner", seen[timeoutCauseOwner], timeoutCauseOwner)
	}
	for copy := range timeoutCauseKnownCopies {
		if seen[copy] != 1 {
			t.Errorf("%s is listed as a known copy but was found %d times; remove the stale entry", copy, seen[copy])
		}
	}
}

// timeoutCauseMappings names every Err method in the file that reads
// context.Cause and answers context.DeadlineExceeded.
func timeoutCauseMappings(t *testing.T, filename, rel string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	alias := ""
	for _, spec := range f.Imports {
		if spec.Path.Value == strconv.Quote("context") {
			alias = "context"
			if spec.Name != nil {
				alias = spec.Name.Name
			}
		}
	}
	if alias == "" {
		return nil
	}
	var found []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv == nil || fn.Name.Name != "Err" || fn.Body == nil || len(fn.Recv.List) != 1 {
			continue
		}
		uses := make(map[string]bool)
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				if id, ok := sel.X.(*ast.Ident); ok && id.Obj == nil && id.Name == alias {
					uses[sel.Sel.Name] = true
				}
			}
			return true
		})
		if !uses["Cause"] || !uses["DeadlineExceeded"] {
			continue
		}
		receiver := fn.Recv.List[0].Type
		if star, ok := receiver.(*ast.StarExpr); ok {
			receiver = star.X
		}
		name := "?"
		if id, ok := receiver.(*ast.Ident); ok {
			name = id.Name
		}
		found = append(found, rel+": "+name+".Err")
	}
	return found
}

func walkWorkspaceProductionFiles(t *testing.T, check func(t *testing.T, filename, rel string)) {
	t.Helper()
	root := filepath.Join("..", "..")
	raw, err := os.ReadFile(filepath.Join(root, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	work, err := modfile.ParseWork("go.work", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	modules := make(map[string]bool)
	for _, use := range work.Use {
		modules[filepath.Clean(use.Path)] = true
	}
	if len(modules) != 3 || !modules["."] || !modules["core"] || !modules["sdlc-contract"] {
		t.Fatalf("unexpected workspace module inventory: %v", modules)
	}
	for module := range modules {
		if _, err := os.Stat(filepath.Join(root, module, "go.mod")); err != nil {
			t.Fatal(err)
		}
		err := fs.WalkDir(os.DirFS(filepath.Join(root, module)), ".", func(rel string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if rel != "." && (strings.HasPrefix(entry.Name(), ".") || entry.Name() == "vendor" || module == "." && modules[rel]) {
					return fs.SkipDir
				}
				return nil
			}
			if strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go") {
				check(t, filepath.Join(root, module, rel), filepath.ToSlash(filepath.Join(module, rel)))
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func checkTimeoutSourceFile(t *testing.T, filename, rel string) {
	t.Helper()
	const pkg = "wefthq.dev/weft/core/execproc"
	const representation = "core/execproc/execproc.go"
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filename, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	defining := filepath.ToSlash(filepath.Dir(rel)) == "core/execproc" && f.Name.Name == "execproc"
	alias := ""
	for _, spec := range f.Imports {
		if spec.Path.Value == strconv.Quote(pkg) {
			alias = "execproc"
			if spec.Name != nil {
				alias = spec.Name.Name
			}
		}
	}
	if alias == "" && !defining {
		return
	}
	guarded := map[string]bool{
		"WithTimeoutSource": true, "TimeoutArm": true, "OwnedTimeoutSource": true,
		"OwnedTimeoutSourceContext": true, "TimeoutSourceFromContext": true,
	}
	reference := func(node ast.Node) string {
		switch x := node.(type) {
		case *ast.SelectorExpr:
			id, ok := x.X.(*ast.Ident)
			if ok && id.Obj == nil && id.Name == alias && guarded[x.Sel.Name] {
				return x.Sel.Name
			}
		case *ast.Ident:
			if (alias == "." || defining) && guarded[x.Name] {
				return x.Name
			}
		}
		return ""
	}
	for _, decl := range f.Decls {
		fn, _ := decl.(*ast.FuncDecl)
		function := ""
		if fn != nil {
			function = fn.Name.Name
		}
		allowed := make(map[ast.Node]bool)
		ast.Inspect(decl, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.FuncDecl:
				if rel == representation {
					allowed[x.Name] = guarded[x.Name.Name]
				}
			case *ast.TypeSpec:
				if rel == representation {
					allowed[x.Name] = guarded[x.Name.Name]
				}
			case *ast.CallExpr:
				switch reference(x.Fun) {
				case "TimeoutSourceFromContext":
					if len(x.Args) == 1 && !x.Ellipsis.IsValid() {
						allowed[x.Fun] = true
					}
					for _, site := range timeoutOwnerSites {
						wantArgs := 2
						if site.owner == "worker-watchdog" {
							wantArgs = 3
						}
						if site.path == rel && site.function == function && len(x.Args) == wantArgs &&
							timeoutLiteral(x.Args[1], site.owner) && !x.Ellipsis.IsValid() {
							allowed[x.Fun] = true
						}
					}
				case "OwnedTimeoutSourceContext":
					if rel == "plugins/weft-local/internal/storage/sqlite/sqlite.go" && function == "walOpenContext" && len(x.Args) == 4 &&
						timeoutLiteral(x.Args[2], "sqlite-wal-open") && timeoutLiteral(x.Args[3], "sqlite-wal-retry") {
						allowed[x.Fun] = true
					}
				}
			case *ast.SelectorExpr:
				// A selector's field token is not a bare import reference.
				allowed[x.Sel] = true
			}
			name := reference(n)
			if rel == representation && (name == "TimeoutArm" || name == "OwnedTimeoutSource") {
				return true
			}
			if name != "" && !allowed[n] {
				t.Errorf("%s:%d: unauthorized production %s reference", rel, fset.Position(n.Pos()).Line, name)
			}
			return true
		})
	}
}

func timeoutLiteral(expr ast.Expr, value string) bool {
	lit, ok := expr.(*ast.BasicLit)
	return ok && lit.Kind == token.STRING && lit.Value == strconv.Quote(value)
}
