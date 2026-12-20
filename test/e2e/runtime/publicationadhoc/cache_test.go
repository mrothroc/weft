//go:build unix

package publicationadhoc

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"wefthq.dev/weft/test/e2e/internal/e2eutil"
)

func TestVerificationGateNeverUsesEngineGoCache(t *testing.T) {
	f := e2eutil.NewPublicationWorkspace(t, true, e2eutil.PublicationWorkflow, "")
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	defaults := exec.Command(realGo, "env", "GOCACHE", "GOMODCACHE")
	defaults.Dir = f.Env.Home
	defaults.Env = []string{"HOME=" + f.Env.Home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.TempDir()}
	paths, err := defaults.Output()
	if err != nil {
		t.Fatal(err)
	}
	dirs := strings.Split(strings.TrimSpace(string(paths)), "\n")
	if len(dirs) != 2 {
		t.Fatalf("go env: %q", paths)
	}
	for _, dir := range dirs {
		checkEmptyCache(t, dir)
	}
	write := func(name, body string) {
		e2eutil.WritePublicationFixture(t, filepath.Join(f.Env.Root, name), body, 0700)
	}
	proxy := cacheProxy(t)
	write("go.mod", "module example.invalid/cache\n\ngo 1.24.0\n\nrequire example.invalid/dep v1.0.0\n")
	write("go.sum", `example.invalid/dep v1.0.0 h1:Q28JHNwRS7Zdc7ZMMrW1z5jZGYXYgjKxuz/AdK43ciE=
example.invalid/dep v1.0.0/go.mod h1:paLzL+o5MnYZotBF6edVRIkw2zYYlXkYR8IAQcAh0h4=
`)
	write("answer.go", "package answer\nconst Value = 0\n")
	write("answer_test.go", "package answer\nimport (\"testing\"; \"example.invalid/dep\")\nfunc TestValue(t *testing.T){if Value!=dep.Value{t.Fatal(Value)}}\n")
	f.Git("add", "go.mod", "go.sum", "answer.go", "answer_test.go")
	f.Git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "gate inputs")
	write("bin/codex", fmt.Sprintf(`#!/bin/sh
set -eu
cat >/dev/null
printf '%%s\n' "$GOCACHE" > '%s/engine'
printf 'package answer\nconst Value = 42\n' > answer.go
git add answer.go
git -c user.name=Fixture -c user.email=fixture@example.invalid commit -qm change
echo done
`, f.Observation))
	// PreparePublicationWork exports its own cache. Observe the unmodified child here.
	write("bin/go", fmt.Sprintf(`#!/bin/sh
set -eu
export GOPROXY='%s' GOSUMDB=off GOWORK=off GOFLAGS=-modcacherw
{
pwd
echo "${GOCACHE-unset}"
echo "${GOMODCACHE-unset}"
'%s' env GOCACHE GOMODCACHE
} > '%s/'"$1"
exec '%s' "$@"
`, proxy, realGo, f.Observation, realGo))
	f.ChildEnv = append(f.ChildEnv, "GOCACHE="+t.TempDir(), "GOMODCACHE="+t.TempDir(), "WEFT_PLUGIN_ENV_MODE=enforce")
	task := f.Env.CreateTask(t, f.Project, "cache test", "Commit a Go change.")
	out, err := f.CLI("tasks", "dispatch", task, "--placement", "adhoc", "--executor", "codex", "--root", f.Env.Root)
	if err != nil || !strings.Contains(string(out), `gate="verification"`) || !strings.Contains(string(out), "outcome=completed") {
		t.Fatalf("dispatch: %v %s", err, out)
	}
	engine := f.Observed("engine")
	t.Logf("engine GOCACHE=%s", engine)
	if engine != filepath.Join(f.Runtime, "codex-go-build") {
		t.Fatalf("unexpected engine cache %q", engine)
	}
	build, mod := filepath.Join(f.Runtime, "host-go-cache", "build"), filepath.Join(f.Runtime, "host-go-cache", "mod")
	if _, err := os.Stat(filepath.Join(mod, "example.invalid", "dep@v1.0.0", "dep.go")); err != nil {
		t.Error(err)
	}
	if entries, err := os.ReadDir(build); err != nil || len(entries) == 0 {
		t.Errorf("empty build cache: %v", err)
	}
	for _, phase := range []string{"build", "test"} {
		fields := strings.Split(f.Observed(phase), "\n")
		t.Logf("%s cwd, raw and effective caches: %q", phase, fields)
		if len(fields) != 5 || fields[1] == engine || fields[1] != build || fields[2] != mod || fields[3] != build || fields[4] != mod {
			t.Errorf("%s: want gate caches %s %s, engine %s", phase, build, mod, engine)
		}
	}
	for _, dir := range dirs {
		checkEmptyCache(t, dir)
	}
}

func checkEmptyCache(t *testing.T, dir string) {
	t.Helper()
	count := 0
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if path == dir && os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !d.IsDir() {
			count++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %d files", dir, count)
	if count != 0 {
		t.Errorf("unexpected default cache writes under %s", dir)
	}
}

// Serve one checksummed dependency entirely from disk. The matching go.sum
// above keeps the gate checkout clean even on a cold module cache.
func cacheProxy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	prefix := filepath.Join(dir, "example.invalid", "dep", "@v", "v1.0.0")
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	file, err := w.Create("example.invalid/dep@v1.0.0/dep.go")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("package dep\nconst Value=42\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	e2eutil.WritePublicationFixture(t, prefix+".zip", buf.String(), 0600)
	e2eutil.WritePublicationFixture(t, prefix+".mod", "module example.invalid/dep\n", 0600)
	e2eutil.WritePublicationFixture(t, prefix+".info", `{"Version":"v1.0.0","Time":"2020-01-01T00:00:00Z"}`, 0600)
	return (&url.URL{Scheme: "file", Path: dir}).String()
}
