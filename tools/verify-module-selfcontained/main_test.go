package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// writeTree materialises a map of relative path -> content under a temp root.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestFindGoWorkWalksUp(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.work":     "go 1.24.0\n\nuse ( ./a )\n",
		"a/go.mod":    "module example.com/a\n\ngo 1.24.0\n",
		"a/deep/x.go": "package x\n",
	})
	found, err := findGoWork(filepath.Join(root, "a", "deep"))
	if err != nil {
		t.Fatalf("findGoWork: %v", err)
	}
	want := filepath.Join(root, "go.work")
	if found != want {
		t.Fatalf("findGoWork = %q, want %q", found, want)
	}
}

func TestFindGoWorkAbsentFailsClosed(t *testing.T) {
	root := t.TempDir()
	if _, err := findGoWork(root); err == nil {
		t.Fatal("findGoWork: want error when no go.work exists, got nil")
	}
}

func TestReadModulesReadsEveryUseEntry(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.work":              "go 1.24.0\n\nuse (\n\t.\n\t./core\n\t./sdlc-contract\n)\n",
		"core/go.mod":          "module example.com/core\n\ngo 1.24.0\n",
		"sdlc-contract/go.mod": "module example.com/sdlc\n\ngo 1.24.0\n",
		"go.mod":               "module example.com/root\n\ngo 1.24.0\n",
	})
	modules, err := readModules(filepath.Join(root, "go.work"))
	if err != nil {
		t.Fatalf("readModules: %v", err)
	}
	if len(modules) != 3 {
		t.Fatalf("readModules returned %d modules, want 3: %+v", len(modules), modules)
	}
	// The list must be derived from go.work, not hardcoded: a fourth member
	// would land here without a code change.
	for _, m := range modules {
		if !filepath.IsAbs(m.dir) {
			t.Errorf("module %q dir %q is not absolute", m.label, m.dir)
		}
		if !strings.HasPrefix(m.dir, root) {
			t.Errorf("module %q dir %q is outside the workspace root %q", m.label, m.dir, root)
		}
	}
}

func TestReadModulesEmptyUseFailsClosed(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.work": "go 1.24.0\n",
	})
	if _, err := readModules(filepath.Join(root, "go.work")); err == nil {
		t.Fatal("readModules: want error for an empty use block, got nil")
	} else if !strings.Contains(err.Error(), "empty use block") {
		t.Fatalf("readModules error does not name the cause: %v", err)
	}
}

func TestRunFailsClosedWithoutGoWork(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(t.TempDir(), &stdout, &stderr); code != 2 {
		t.Fatalf("run without go.work = %d, want 2 (operational refusal)", code)
	}
	if !strings.Contains(stderr.String(), guardName) {
		t.Fatalf("refusal does not name the guard: %q", stderr.String())
	}
}

func TestRunMissingModuleDirectoryIsOperational(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.work":        "go 1.24.0\n\nuse (\n\t./present\n\t./absent\n)\n",
		"present/go.mod": "module example.com/present\n\ngo 1.24.0\n",
	})
	var stdout, stderr bytes.Buffer
	code := run(root, &stdout, &stderr)
	// A missing directory is a workspace-integrity error, not a go.mod
	// verdict: exit 2 (refuse), never 1 and never 0.
	if code != 2 {
		t.Fatalf("run with a missing module directory = %d, want 2; stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "absent") {
		t.Fatalf("refusal does not name the missing module: %q", stderr.String())
	}
}

// TestRunReportsOffendingModule proves the message contract that the Makefile
// selftest greps for: a failing module is identified by its go.work-relative
// label AND its directory, and the build output is included.
func TestRunReportsOffendingModule(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.work":        "go 1.24.0\n\nuse (\n\t./healthy\n\t./broken\n)\n",
		"healthy/go.mod": "module example.com/healthy\n\ngo 1.24.0\n",
		"healthy/a.go":   "package healthy\n",
		"broken/go.mod":  "module example.com/broken\n\ngo 1.24.0\n",
	})
	original := checkModule
	checkModule = func(m module) (string, error) {
		if strings.HasSuffix(m.dir, "broken") {
			// A real *exec.ExitError, so this is classified as a module
			// verdict (exit 1) rather than an operational refusal (exit 2).
			return "`go vet ./...` failed:\nboom: simulated build failure", exec.Command("false").Run()
		}
		return "", nil
	}
	t.Cleanup(func() { checkModule = original })

	var stdout, stderr bytes.Buffer
	if code := run(root, &stdout, &stderr); code != 1 {
		t.Fatalf("run with one failing module = %d, want 1; stderr=%q", code, stderr.String())
	}
	out := stderr.String()
	if !strings.Contains(out, "./broken") {
		t.Errorf("failure does not name the offending module label: %q", out)
	}
	if !strings.Contains(out, filepath.Join(root, "broken")) {
		t.Errorf("failure does not name the offending module directory: %q", out)
	}
	if !strings.Contains(out, "simulated build failure") {
		t.Errorf("failure does not include the child build output: %q", out)
	}
	if strings.Contains(out, "healthy") {
		t.Errorf("failure names a healthy module: %q", out)
	}
}

// TestRunSuccessCountsModules proves the success line reports how many modules
// were checked, so a degenerate run cannot masquerade as a pass.
func TestRunSuccessCountsModules(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.work":  "go 1.24.0\n\nuse (\n\t./a\n\t./b\n)\n",
		"a/go.mod": "module example.com/a\n\ngo 1.24.0\n",
		"b/go.mod": "module example.com/b\n\ngo 1.24.0\n",
	})
	original := checkModule
	checkModule = func(module) (string, error) { return "", nil }
	t.Cleanup(func() { checkModule = original })

	var stdout, stderr bytes.Buffer
	if code := run(root, &stdout, &stderr); code != 0 {
		t.Fatalf("run with all modules building = %d, want 0; stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "2 module(s)") {
		t.Fatalf("success line does not report the module count: %q", stdout.String())
	}
}

// TestRealCheckModuleCatchesTestOnlyImport is the unit-level proof of the
// blind spot this guard exists to close: `go build` ignores _test.go files, so
// a module whose go.mod omits a dependency imported only from a test file
// builds green. realCheckModule runs vet as well, which type-checks test files
// and fails on exactly that missing requirement.
func TestRealCheckModuleCatchesTestOnlyImport(t *testing.T) {
	root := writeTree(t, map[string]string{
		"moda/go.mod":       "module example.com/moda\n\ngo 1.24.0\n",
		"moda/moda.go":      "package moda\n\nfunc Value() string { return \"a\" }\n",
		"modb/go.mod":       "module example.com/modb\n\ngo 1.24.0\n",
		"modb/modb.go":      "package modb\n\nfunc Use() string { return \"b\" }\n",
		"modb/modb_test.go": "package modb\n\nimport (\n\t\"testing\"\n\n\t\"example.com/moda\"\n)\n\nfunc TestUse(t *testing.T) {\n\tif moda.Value() != \"a\" {\n\t\tt.Fatal(\"no\")\n\t}\n}\n",
	})
	// Sanity: without the require/replace, build alone would pass.
	buildCmd := exec.Command("go", "build", "./...")
	buildCmd.Dir = filepath.Join(root, "modb")
	buildCmd.Env = envWithGOWORKOff()
	if err := buildCmd.Run(); err != nil {
		t.Fatalf("build-only precondition failed (expected a false green): %v", err)
	}

	output, err := realCheckModule(module{label: "./modb", dir: filepath.Join(root, "modb")})
	if err == nil {
		t.Fatalf("realCheckModule accepted a test-only missing requirement; output=%q", output)
	}
	if !strings.Contains(output, "`go vet ./...` failed") {
		t.Fatalf("failure output does not name vet as the failing command: %q", output)
	}
	if !strings.Contains(output, "example.com/moda") {
		t.Fatalf("failure output does not surface the missing package: %q", output)
	}
}

// TestRunNonExitErrorIsOperational pins finding-2 behaviour: an execution
// error that is not an *exec.ExitError (the go binary could not be started) is
// a workspace-integrity refusal (exit 2), never a module verdict (exit 1).
func TestRunNonExitErrorIsOperational(t *testing.T) {
	root := writeTree(t, map[string]string{
		"go.work":  "go 1.24.0\n\nuse (\n\t./a\n)\n",
		"a/go.mod": "module example.com/a\n\ngo 1.24.0\n",
	})
	original := checkModule
	checkModule = func(module) (string, error) { return "", os.ErrPermission }
	t.Cleanup(func() { checkModule = original })

	var stdout, stderr bytes.Buffer
	if code := run(root, &stdout, &stderr); code != 2 {
		t.Fatalf("run with a non-ExitError execution failure = %d, want 2; stderr=%q", code, stderr.String())
	}
}

// TestEnvWithGOWORKOffDropsInheritedValue proves the child environment cannot
// inherit a workspace: an existing GOWORK is removed before "off" is appended.
func TestEnvWithGOWORKOffDropsInheritedValue(t *testing.T) {
	t.Setenv("GOWORK", "/some/other/go.work")
	env := envWithGOWORKOff()
	seen := 0
	for _, kv := range env {
		if strings.HasPrefix(kv, "GOWORK=") {
			seen++
			if kv != "GOWORK=off" {
				t.Fatalf("inherited GOWORK survived: %q", kv)
			}
		}
	}
	if seen != 1 {
		t.Fatalf("GOWORK appears %d times in child env, want exactly 1", seen)
	}
}
