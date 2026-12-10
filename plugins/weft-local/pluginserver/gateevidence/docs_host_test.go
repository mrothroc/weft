package gateevidence_test

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"wefthq.dev/weft/internal/testutil/bundledprereq"
	"wefthq.dev/weft/internal/testutil/e2ehost"
	"wefthq.dev/weft/internal/testutil/gotestenv"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

var docsHostOnce sync.Once
var docsHostDirectory, docsHostBinary string
var docsHostError error

// Package-owned lifetime keeps the once-built host available across subtests.
func TestMain(m *testing.M) {
	os.Exit(runtimeenv.Run(func() int {
		code := m.Run()
		if docsHostDirectory != "" {
			if err := os.RemoveAll(docsHostDirectory); err != nil {
				fmt.Fprintln(os.Stderr, err)
				code = 1
			}
		}
		return code
	}))
}

// hostModuleRoot resolves the repository root from this test file's location.
func hostModuleRoot(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("locate host module root")
	}
	return filepath.Clean(filepath.Join(filepath.Dir(file), "..", "..", "..", ".."))
}

// newDocsHostDirectory creates the package-owned build directory. TestMain
// removes it after every test has exited, so a run leaves no
// weft-docs-host-* entry in TMPDIR.
func newDocsHostDirectory() (string, error) {
	return os.MkdirTemp("", "weft-docs-host-")
}

// Build current source rather than executing an unrelated repo-root artifact.
// Make's stage-bundled-binary prerequisite supplies the embedded plugin payload.
func docsGeneratorHost(t *testing.T, cacheEnv []string) string {
	t.Helper()
	root := hostModuleRoot(t)
	// Fail here, naming the missing prerequisite, instead of letting a
	// placeholder-only host fail later with "did not materialize cold cache".
	bundledprereq.RequireRuntimeBinary(t, root)
	docsHostOnce.Do(func() {
		docsHostDirectory, docsHostError = newDocsHostDirectory()
		if docsHostError != nil {
			return
		}
		name := "weft"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		docsHostBinary = filepath.Join(docsHostDirectory, name)
		// Preserve Go caches despite the fixture HOME.
		env := docsHostBuildEnv(t, cacheEnv, os.Getenv("HOME"))
		docsHostError = e2ehost.BuildBinary(t.Context(), root, docsHostBinary, env)
	})
	if docsHostError != nil {
		t.Fatal(docsHostError)
	}
	return docsHostBinary
}

// TestDocsHostDirectoryIsHermetic runs the host-building child with a private
// TMPDIR and proves the package cleanup removed its weft-docs-host-* directory
// before the child exited.
func TestDocsHostDirectoryIsHermetic(t *testing.T) {
	if os.Getenv("WEFT_DOCS_HOST_HERMETIC_CHILD") == "1" {
		return
	}
	tmp := t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	child := exec.CommandContext(t.Context(), exe, "-test.run=^TestDocsHostDirectoryHermeticChild$")
	// os.TempDir reads TMPDIR on Unix and TMP or TEMP on Windows.
	child.Env = append(os.Environ(), "TMPDIR="+tmp, "TMP="+tmp, "TEMP="+tmp, "WEFT_DOCS_HOST_HERMETIC_CHILD=1")
	output, err := child.CombinedOutput()
	if err != nil {
		t.Fatalf("hermetic child failed: %v\n%s", err, output)
	}
	if !strings.Contains(string(output), "weft-docs-host-") {
		t.Fatalf("child did not build into a weft-docs-host-* directory:\n%s", output)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "weft-docs-host-") {
			t.Fatalf("child left %s in TMPDIR %s; the package cleanup did not run", entry.Name(), tmp)
		}
	}
}

// TestDocsHostDirectoryHermeticChild is the child half of
// TestDocsHostDirectoryIsHermetic; it creates the same directory the host
// builder uses and reports it so the parent can prove TestMain removed it.
func TestDocsHostDirectoryHermeticChild(t *testing.T) {
	if os.Getenv("WEFT_DOCS_HOST_HERMETIC_CHILD") != "1" {
		return
	}
	dir, err := newDocsHostDirectory()
	if err != nil {
		t.Fatal(err)
	}
	docsHostDirectory = dir
	fmt.Println(dir)
}

// Snapshot caches while HOME still belongs to the invoking Go test process.
func docsGeneratorGoCacheEnv(t *testing.T) []string {
	t.Helper()
	command := exec.CommandContext(t.Context(), "go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOPATH")
	command.Env = docsHostBuildEnv(t, nil, "")
	output, err := command.Output()
	if err != nil {
		t.Fatalf("resolve host Go caches before HOME isolation: %v", err)
	}
	var values map[string]string
	if err := json.Unmarshal(output, &values); err != nil {
		t.Fatal(err)
	}
	env := make([]string, 0, 3)
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		if values[name] == "" {
			t.Fatalf("go env returned empty %s", name)
		}
		env = append(env, name+"="+values[name])
	}
	return env
}
func docsHostBuildEnv(t *testing.T, cacheEnv []string, ownedHome string) []string {
	return gotestenv.NoTelemetry(t, append(os.Environ(), cacheEnv...), ownedHome)
}

func TestDocsGeneratorBuildEnvPreservesGoCaches(t *testing.T) {
	originalHome := t.TempDir()
	t.Setenv("HOME", originalHome)
	t.Setenv("USERPROFILE", originalHome)
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		t.Setenv(name, "")
	}
	read := func(env []string) map[string]string {
		t.Helper()
		command := exec.Command("go", "env", "-json", "GOCACHE", "GOMODCACHE", "GOPATH")
		command.Env = gotestenv.NoTelemetry(t, env, os.Getenv("HOME"))
		raw, err := command.Output()
		if err != nil {
			t.Fatal(err)
		}
		var values map[string]string
		if err := json.Unmarshal(raw, &values); err != nil {
			t.Fatal(err)
		}
		return values
	}
	before := read(os.Environ())
	cacheEnv := docsGeneratorGoCacheEnv(t)
	fixtureHome := t.TempDir()
	t.Setenv("HOME", fixtureHome)
	t.Setenv("USERPROFILE", fixtureHome)
	env := docsHostBuildEnv(t, cacheEnv, os.Getenv("HOME"))
	// The go command's detached telemetry writer once outlived a child and
	// wrote into the fixture HOME while TempDir cleanup removed it. Children
	// must see telemetry off in the fixture configuration.
	mode := exec.Command("go", "telemetry")
	mode.Env = env
	if out, err := mode.Output(); err != nil || strings.TrimSpace(string(out)) != "off" {
		t.Fatalf("fixture Go telemetry mode = %q (err %v), want off", strings.TrimSpace(string(out)), err)
	}
	after := read(env)
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH"} {
		if after[name] != before[name] {
			t.Errorf("%s moved with fixture HOME: %q want %q", name, after[name], before[name])
		}
	}
}
