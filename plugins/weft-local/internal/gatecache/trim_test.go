//go:build linux || darwin

package gatecache

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func seed(t *testing.T, build, mod string) *os.Root {
	t.Helper()
	r, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeHandle(r) })
	for _, dir := range []string{"cache", "cache/build", "cache/mod", "cache/build/sub"} {
		if err := r.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, data := range map[string]string{"build/sub/object": build, "mod/source": mod} {
		if err := r.WriteFile("cache/"+path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestPrepareTrimsIdleBuildOverLimit(t *testing.T) {
	r := seed(t, "1234567", "ab")
	_, err := prepare(testScope(t), r, "cache", 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Stat("cache/build/sub/object"); !os.IsNotExist(err) {
		t.Fatalf("object remains: %v", err)
	}
	if got, err := r.ReadFile("cache/mod/source"); err != nil || string(got) != "ab" {
		t.Fatalf("module: %q %v", got, err)
	}
}

func TestPrepareNeverTrimsConcurrentHolder(t *testing.T) {
	if dir := os.Getenv("WEFT_TEST_HELD_PAIR"); dir != "" {
		r, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer closeHandle(r)
		if _, err := prepare(testScope(t), r, "cache", 5); !errors.Is(err, errOverBudget) {
			t.Fatalf("busy pair: %v", err)
		}
		return
	}
	r := seed(t, "1", "ab")
	ctx, first := WithScope(t.Context())
	defer first.Finish(ctx, true)
	if _, err := prepare(ctx, r, "cache", 5); err != nil {
		t.Fatal(err)
	}
	other, second := WithScope(t.Context())
	defer second.Finish(other, true)
	if _, err := prepare(other, r, "cache", 5); err != nil {
		t.Fatal(err)
	}
	if err := r.WriteFile("cache/build/sub/object", []byte("1234567"), 0600); err != nil {
		t.Fatal(err)
	}
	first.Finish(ctx, true)
	bounded, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(bounded, self, "-test.run=^TestPrepareNeverTrimsConcurrentHolder$")
	cmd.Env = append(os.Environ(), "WEFT_TEST_HELD_PAIR="+r.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("contender: %v %s", err, out)
	}
	if data, err := r.ReadFile("cache/build/sub/object"); err != nil || string(data) != "1234567" {
		t.Fatalf("changed while held: %s %v", data, err)
	}
	if _, err := r.Stat("cache/trim.log"); !os.IsNotExist(err) {
		t.Fatalf("unexpected trim: %v", err)
	}
	second.Finish(other, false)
	if _, err := prepare(testScope(t), r, "cache", 5); !errors.Is(err, errOverBudget) {
		t.Fatalf("lost unresolved registration: %v", err)
	}
}

func TestTrimLogReportsRemovedBytes(t *testing.T) {
	r := seed(t, "1234567", "ab")
	ctx, s := WithScope(t.Context())
	defer s.Finish(ctx, true)
	if _, err := prepare(ctx, r, "cache", 5); err != nil {
		t.Fatal(err)
	}
	if err := r.WriteFile("cache/build/new", []byte("123"), 0600); err != nil {
		t.Fatal(err)
	}
	s.Finish(ctx, true)
	if _, err := r.Stat("cache/build/new"); !os.IsNotExist(err) {
		t.Fatalf("last release did not trim at equality: %v", err)
	}
	f, err := r.Open("cache/trim.log")
	if err != nil {
		t.Fatal(err)
	}
	defer closeHandle(f)
	decoder := json.NewDecoder(f)
	for _, want := range []struct {
		trigger string
		bytes   int64
	}{{"admission", 7}, {"release", 3}} {
		var record struct {
			Trigger string
			Removed int64 `json:"removed_bytes"`
			Outcome string
		}
		if err := decoder.Decode(&record); err != nil || record.Trigger != want.trigger || record.Removed != want.bytes || record.Outcome != "complete" {
			t.Fatalf("%+v: %v", record, err)
		}
	}
	if decoder.More() {
		t.Fatal("duplicate trim")
	}
}

func TestTrimRejectsUnsafeTree(t *testing.T) {
	for _, name := range []string{"build/link", "trim.log"} {
		t.Run(name, func(t *testing.T) {
			r := seed(t, "1234567", "ab")
			if err := os.Symlink(r.Name()+"/cache/mod/source", r.Name()+"/cache/"+name); err != nil {
				t.Fatal(err)
			}
			if _, err := prepare(testScope(t), r, "cache", 5); err == nil {
				t.Fatal("accepted symlink")
			}
			for path, want := range map[string]string{"build/sub/object": "1234567", "mod/source": "ab"} {
				if data, err := r.ReadFile("cache/" + path); err != nil || string(data) != want {
					t.Fatalf("changed %s: %s %v", path, data, err)
				}
			}
		})
	}
}

func TestPartialTrimCountsOnlyRemovedFiles(t *testing.T) {
	r := seed(t, "1234567", "ab")
	build, err := r.OpenRoot("cache/build")
	if err != nil {
		t.Fatal(err)
	}
	defer closeHandle(build)
	if err := build.WriteFile("first", []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := build.Stat(".")
	if err != nil {
		t.Fatal(err)
	}
	n, err := emptyBuild(t.Context(), build, info, func(name string) error {
		if name == "sub/object" {
			return os.ErrPermission
		}
		return build.Remove(name)
	})
	if !errors.Is(err, os.ErrPermission) || n != 3 {
		t.Fatalf("removed %d: %v", n, err)
	}
}

func TestModuleBudgetPreservesBothTrees(t *testing.T) {
	r := seed(t, "1234567", "abcde")
	for _, limit := range []int64{5, 4} {
		if _, err := prepare(testScope(t), r, "cache", limit); !errors.Is(err, errOverBudget) {
			t.Fatalf("module-only excess: %v", err)
		}
		for path, want := range map[string]string{"build/sub/object": "1234567", "mod/source": "abcde"} {
			if data, err := r.ReadFile("cache/" + path); err != nil || string(data) != want {
				t.Fatalf("changed %s: %s %v", path, data, err)
			}
		}
	}
}

func TestTrimPreservesOfflineBuild(t *testing.T) {
	r := seed(t, "", "")
	project, proxy := t.TempDir(), t.TempDir()
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(project, "go.mod"), "module example.invalid/project\n\ngo 1.24.0\nrequire example.invalid/dep v1.0.0\n")
	write(filepath.Join(project, "lib.go"), "package project\nimport \"example.invalid/dep\"\nconst Value=dep.Value\n")
	prefix := filepath.Join(proxy, "example.invalid/dep/@v/v1.0.0")
	var buf bytes.Buffer
	archive := zip.NewWriter(&buf)
	entry, err := archive.Create("example.invalid/dep@v1.0.0/dep.go")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("package dep\nconst Value=42\n")); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	write(prefix+".zip", buf.String())
	write(prefix+".mod", "module example.invalid/dep\n")
	write(prefix+".info", `{"Version":"v1.0.0","Time":"2020-01-01T00:00:00Z"}`)
	build := func(paths Paths, source string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", "build", "-mod=mod", ".")
		cmd.Dir = project
		cmd.Env = append(paths.Apply(nil, project), "GOWORK=off", "GOENV=off", "GOFLAGS=-modcacherw", "GOSUMDB=off", "GOPROXY="+source, "GONOPROXY=none")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("proxy %s: %v %s", source, err, out)
		}
	}
	dir := filepath.Join(r.Name(), "cache")
	build(Paths{filepath.Join(dir, "build"), filepath.Join(dir, "mod")}, (&url.URL{Scheme: "file", Path: proxy}).String())
	write(filepath.Join(dir, "build", "excess"), string(make([]byte, 8192)))
	paths, err := prepare(testScope(t), r, "cache", 8192)
	if err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(paths.Build); err != nil || len(entries) != 0 {
		t.Fatalf("expected cold build: %v %v", entries, err)
	}
	build(paths, "off")
}
