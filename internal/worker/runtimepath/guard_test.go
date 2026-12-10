package runtimepath

import (
	"errors"
	"go/scanner"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/core/testutil/gitfixture"
	"wefthq.dev/weft/core/testutil/sourcefiles"
)

func TestWorkerRuntimePathGuardControls(t *testing.T) {
	bad := []string{
		`func f(){ suffix := "/.weft/" + "/runtime"; root := home + suffix; _ = root }`,
		`func f(){ suffix := "/.weft/./" + "/runtime"; _ = filepath.Clean(home + suffix) }`,
		`func f(){ suffix := "/.weft/" + "runtime"; root := home + suffix; _ = root }`,
		`func f(){ x := "/tmp/a b/.weft/runtime"; _ = x }`,
		`func f(){ x := ".weft/runtime/workers"; _ = x }`,
		`func f(){ _ = filepath.Join(home,".weft","runtime") }`,
		`func f(){ const a="run"; const b="time"; _ = filepath.Join(home,".weft",a+b) }`,
		`func f(){ a:="run"; b:="time"; _ = filepath.Join(home,".weft",a+b,"workers") }`,
		`func f(){ join:=fp.Join; _ = join(home,".weft","runtime") }`,
		`func f(){ x,_:=runtimeregistry.DefaultBaseDir(); _ = filepath.Dir(x) }`,
		`func f(){ x:=reg.BaseDir(); _ = filepath.Join(x,"..") }`,
		`func f(){ x:=layout.Workers(); _ = filepath.Clean(filepath.Join(x,"..")) }`,
		`func testHelper(){ x,_:=runtimeregistry.DefaultBaseDir(); _ = fp.Join(x,"..") }`,
		`func TestRuntimeLayoutDefaultExpectations(){ _ = filepath.Join(home,".weft","runtime") }`,
	}
	for _, snippet := range bad {
		findings, err := scanRuntimeSource("helper_test.go", []byte("package p\nimport filepath \"path/filepath\"\nimport fp \"path/filepath\"\n"+snippet))
		if err != nil {
			t.Fatal(err)
		}
		if len(findings) == 0 {
			t.Errorf("guard missed positive control: %s", snippet)
		}
	}
	for _, snippet := range []string{
		`func f(){ _ = layout.Workspaces(); _ = filepath.Join(supplied,"workers") }`,
		"// filepath.Join(home,\".weft\",\"runtime\")\nfunc f(){}",
	} {
		findings, err := scanRuntimeSource("valid.go", []byte("package p\n"+snippet))
		if err != nil || len(findings) != 0 {
			t.Fatalf("valid control: %v %v", findings, err)
		}
	}
}

func TestWorkerRuntimePathDerivationsHaveSingleOwner(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("source location unavailable")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", ".."))
	seen, err := scanRuntimeTree(t, root)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"internal/cli/daemon_worker_workspace.go", "plugins/weft-local/pluginserver/bridge_daemon_worker_workspaces.go", "test/e2e/internal/e2eutil/local_worker.go", "internal/worker/runtimepath/runtimepath_test.go", "test/e2e/runtime/worker_concurrency_test.go"} {
		if !seen[path] {
			t.Errorf("guard never visited %s", path)
		}
	}
	t.Logf("scanned %d Go files, including all build tags, test helpers and _test.go", len(seen))
}

func scanRuntimeTree(t *testing.T, root string) (map[string]bool, error) {
	t.Helper()
	sourceRoot, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() {
		if err := sourceRoot.Close(); err != nil {
			t.Error(err)
		}
	})
	seen := map[string]bool{}
	for _, rel := range sourcefiles.Go(t, root) {
		seen[rel] = true
		data, err := sourceRoot.ReadFile(rel)
		if err != nil {
			return nil, err
		}
		findings, err := scanRuntimeSource(rel, data)
		if err != nil {
			return nil, err
		}
		production := strings.HasPrefix(rel, "internal/") || strings.HasPrefix(rel, "core/") || strings.HasPrefix(rel, "cmd/") || strings.HasPrefix(rel, "plugins/")
		if production && !strings.HasSuffix(rel, "_test.go") && !strings.Contains(rel, "/testdata/") && !strings.HasPrefix(rel, "internal/testutil/") {
			environment, scanErr := scanRuntimeEnvironmentSource(rel, data)
			if scanErr != nil {
				return nil, scanErr
			}
			findings = append(findings, environment...)
		}
		for _, finding := range findings {
			t.Error(finding)
		}
	}
	return seen, nil
}

func TestWorkerRuntimePathDerivationsHaveSingleOwnerGitScope(t *testing.T) {
	root := t.TempDir()
	gitfixture.Run(t, root, "init", "--template=", "-q")
	write := func(name, data string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(".gitignore", ".pi-work/\n")
	write("internal/example/valid.go", "package example\n")
	ignored := ".pi-work/fixture/gomodcache/example.com/module@v1.0.0/testdata/invalid.go"
	tracked := "internal/example/invalid.go"
	const invalid = "package example\nfunc (\n"
	write(ignored, invalid)
	gitfixture.Run(t, root, "add", "--", ".gitignore", "internal/example/valid.go")
	t.Run("ignores scratch", func(t *testing.T) {
		if _, err := scanRuntimeTree(t, root); err != nil {
			t.Fatalf("guard rejected the worktree with ignored scratch: %v", err)
		}
	})
	t.Run("rejects tracked invalid Go", func(t *testing.T) {
		write(tracked, invalid)
		gitfixture.Run(t, root, "add", "--", tracked)
		_, err := scanRuntimeTree(t, root)
		var parseErrors scanner.ErrorList
		if !errors.As(err, &parseErrors) || len(parseErrors) == 0 || parseErrors[0].Pos.Filename != tracked {
			t.Fatalf("guard should reject tracked %s with a parse error, got %v", tracked, err)
		}
		t.Log(err)
	})
}

func TestWorkerRuntimeGuardExpectationExemptionIsNarrow(t *testing.T) {
	source := `package runtimepath
 import "path/filepath"
 func TestRuntimeLayoutDefaultExpectations(){
 if layout.Root != filepath.Join(h,".weft","runtime") { panic("bad") }
 if layout.Workers() != filepath.Join(h,".weft","runtime","workers") { panic("bad") }
 _ = filepath.Join(h,".weft","runtime")
 }`
	findings, err := scanRuntimeSource("internal/worker/runtimepath/runtimepath_test.go", []byte(source))
	if err != nil || len(findings) != 1 {
		t.Fatalf("assertion exemption grew: %v %v", findings, err)
	}
}
