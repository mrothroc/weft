//go:build darwin || linux

package workerhardening

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// Go prints a compile command on a cache miss. Vet and link steps can still
// run when all the fixture packages hit the cache.
func hardeningCompiled(trace []byte, pkg string) bool {
	arg := []byte(" -p " + pkg + " ")
	for line := range bytes.SplitSeq(trace, []byte("\n")) {
		if bytes.Contains(line, []byte("/compile ")) && bytes.Contains(line, arg) {
			return true
		}
	}
	return false
}

func TestHardeningCompanionCache(t *testing.T) {
	assertHardeningInfrastructure(t)
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "-x")
	t.Setenv("GOPROXY", "off")
	// A distinct module forces a first compile without discarding cached race dependencies.
	module := "example.invalid/probe" + rand.Text()
	root := t.TempDir()
	hardeningInputGit(t, root, "init", "-q")
	hardeningInputWrite(t, root, "go.mod", "module "+module+"\n\ngo 1.27.0\n")
	if err := os.Mkdir(filepath.Join(root, "dep"), 0700); err != nil {
		t.Fatal(err)
	}
	hardeningInputWrite(t, root, "dep/dep.go", "package dep\nconst Value = 1\n")
	writeTest := func(name string) {
		t.Helper()
		hardeningInputWrite(t, root, "probe_test.go", fmt.Sprintf(`package probe
import (
	"testing"
	"%s/dep"
)
func %s(t *testing.T) { t.Log(dep.Value) }
`, module, name))
	}
	writeTest("TestFirst")
	hardeningInputGit(t, root, "add", "go.mod", "dep/dep.go", "probe_test.go")

	build := func(name string, wantTest, wantDep bool) {
		t.Helper()
		source := t.TempDir()
		copyHardeningSource(t, root, source)
		output := filepath.Join(t.TempDir(), "probe.test")
		trace := hardeningGo(t, source, ".", output)
		if !bytes.Contains(trace, []byte("WORK=")) || !bytes.Contains(trace, []byte(output)) {
			t.Fatal("missing Go build trace for fixture output")
		}
		test, dep := hardeningCompiled(trace, module), hardeningCompiled(trace, module+"/dep")
		if test != wantTest || dep != wantDep {
			t.Fatalf("snapshot %s compiled test=%t dependency=%t, want test=%t dependency=%t", source, test, dep, wantTest, wantDep)
		}
		//nolint:gosec // G702: this invocation compiled the private fixture at output.
		cmd := exec.CommandContext(t.Context(), output, "-test.list=^Test")
		if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != name {
			t.Fatalf("expected %s in fixture: %v %s", name, err, out)
		}
	}
	build("TestFirst", true, true)
	build("TestFirst", false, false)
	writeTest("TestChanged")
	build("TestChanged", true, false)
}

func TestHardeningSnapshotInputs(t *testing.T) {
	assertHardeningInfrastructure(t)
	f := newHardeningInputFixture(t)
	const pending = "core/testutil/fixturephase/phase.go"
	if err := os.MkdirAll(filepath.Join(f.root, filepath.Dir(pending)), 0700); err != nil {
		t.Fatal(err)
	}
	hardeningInputWrite(t, f.root, pending, "untracked companion\n")
	hardeningInputWrite(t, f.root, "untracked.go", "untracked file\n")
	hardeningInputWrite(t, f.root, "tracked-source-control.txt", "working edit\n")
	home := t.TempDir()
	hardeningInputWrite(t, home, "secret", "private sentinel\n")
	if err := os.Symlink(filepath.Join(home, "secret"), filepath.Join(f.root, "link")); err != nil {
		t.Fatal(err)
	}
	hardeningInputGit(t, f.root, "add", "link")
	snapshot := t.TempDir()
	copyHardeningSource(t, f.root, snapshot)
	want := map[string]bool{"go.work": true, ".gitignore": true, "tracked-source-control.txt": true}
	if err := filepath.WalkDir(snapshot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		rel, err := filepath.Rel(snapshot, path)
		if err != nil {
			return err
		}
		if !want[rel] || !entry.Type().IsRegular() {
			return fmt.Errorf("unexpected snapshot input %q", rel)
		}
		original, err := hardeningReadFile(filepath.Join(f.root, rel))
		if err != nil {
			return err
		}
		data, err := hardeningReadFile(path)
		if err != nil {
			return err
		}
		if !bytes.Equal(data, original) {
			return fmt.Errorf("changed snapshot contents for %s", rel)
		}
		delete(want, rel)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(want) != 0 {
		t.Fatalf("missing tracked controls: %v", want)
	}
	if data, err := hardeningReadFile(filepath.Join(home, "secret")); err != nil || string(data) != "private sentinel\n" {
		t.Fatalf("private target changed: %v", err)
	}
}

// Exercise the read boundary directly. Git can reject the symlink before
// copying, but a directory could also be replaced after the index query.
func TestHardeningSnapshotLinks(t *testing.T) {
	root, home := t.TempDir(), t.TempDir()
	hardeningInputWrite(t, home, "secret", "private sentinel")
	if err := os.Symlink(home, filepath.Join(root, "dir")); err != nil {
		t.Fatal(err)
	}
	fd, err := unix.Open(root, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(fd) }()
	data, _, err := readHardeningInput(fd, "dir/secret")
	if data != nil || (!errors.Is(err, unix.ENOTDIR) && !errors.Is(err, unix.ELOOP)) {
		t.Fatalf("expected refusal of linked ancestor, got %d bytes and %v", len(data), err)
	}
}
