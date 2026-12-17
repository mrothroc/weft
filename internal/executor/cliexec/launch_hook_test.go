package cliexec

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/core/execproc"
)

// Exercise the production hook and shared config verifier with fixture build tools.
// The fake linter requires the plain verification invocation.
func TestLaunchEnvironmentOfflinePrecommit(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("source location unavailable")
	}
	source := filepath.Clean(filepath.Join(filepath.Dir(file), "../../.."))
	root := t.TempDir()
	destination, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := destination.Close(); err != nil {
			t.Error(err)
		}
	}()
	write := func(name string, data []byte, mode fs.FileMode) error {
		f, err := destination.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
		if err != nil {
			return err
		}
		_, writeErr := f.Write(data)
		closeErr := f.Close()
		if writeErr != nil {
			return writeErr
		}
		return closeErr
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	copyFile := func(relative string) {
		t.Helper()
		from := filepath.Join(source, relative)
		data, err := os.ReadFile(from)
		if err != nil {
			t.Fatal(err)
		}
		to := filepath.Join(root, relative)
		if err := os.MkdirAll(filepath.Dir(to), 0700); err != nil {
			t.Fatal(err)
		}
		if err := write(relative, data, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{".githooks/pre-commit", "internal/scripts/golangci-lint-bin", "internal/scripts/golangci-lint.sum", "internal/scripts/golangci-config-verify", "internal/scripts/file-length-config.sh", "internal/scripts/file-length-allowlist.txt"} {
		copyFile(name)
	}
	// The staged-gofmt guard is proven by internal/scripts/hook-gofmt-selftest;
	// this fixture isolates the shared config verification, so stub that step.
	if err := write("internal/scripts/lint-gofmt", []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
		t.Fatal(err)
	}
	pinCommand := exec.CommandContext(t.Context(), "make", "--no-print-directory", "-s", "print-golangci-lint-version")
	pinCommand.Dir = source
	pinData, err := pinCommand.Output()
	if err != nil {
		t.Fatalf("cannot resolve linter pin: %v", err)
	}
	pin := strings.TrimSpace(string(pinData))
	makefile := "print-golangci-lint-version:\n\t@echo " + pin + "\nlint-comment-id-leak:\n\t@echo fixture provenance scan\n"
	if err := write("Makefile", []byte(makefile), 0600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	linter := "#!/bin/sh\ncase \"$1\" in\n --version) echo 'version " + strings.TrimPrefix(pin, "v") + "';;\n config) [ \"$2\" = verify ] && [ \"$#\" -eq 2 ] || exit 91; printf verified > '" + root + "/config-verified';;\n run) exit 0;;\n *) exit 92;;\nesac\n"
	if err := write(filepath.Join("bin", "go"), []byte("#!/bin/sh\n[ \"$1\" = vet ] || exit 93\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// The hook uses only the verified pinned install: place the fake linter in
	// the checksum-keyed directory with the receipt install would write.
	dirCommand := exec.CommandContext(t.Context(), filepath.Join(root, "internal/scripts/golangci-lint-bin"), "dir", pin)
	dirData, err := dirCommand.Output()
	if err != nil {
		t.Fatalf("cannot derive the pinned install dir: %v", err)
	}
	installDir, err := filepath.Rel(root, strings.TrimSpace(string(dirData)))
	if err != nil || strings.HasPrefix(installDir, "..") {
		t.Fatalf("pinned install dir %q is outside the fixture: %v", dirData, err)
	}
	if err := os.MkdirAll(filepath.Join(root, installDir), 0700); err != nil {
		t.Fatal(err)
	}
	if err := write(filepath.Join(installDir, "golangci-lint"), []byte(linter), 0700); err != nil {
		t.Fatal(err)
	}
	sums, err := os.ReadFile(filepath.Join(source, "internal/scripts/golangci-lint.sum"))
	if err != nil {
		t.Fatal(err)
	}
	moduleSum := ""
	for _, line := range strings.Split(string(sums), "\n") {
		if f := strings.Fields(line); len(f) == 2 && f[0] == pin {
			moduleSum = f[1]
		}
	}
	digest := sha256.Sum256([]byte(linter))
	work, err := os.ReadFile(filepath.Join(source, "go.work"))
	if err != nil {
		t.Fatal(err)
	}
	buildGo := ""
	for _, line := range strings.Split(string(work), "\n") {
		if v, ok := strings.CutPrefix(line, "toolchain "); ok {
			buildGo = strings.TrimSpace(v)
		}
	}
	receipt := "module_sum=" + moduleSum + "\nbinary_sha256=" + hex.EncodeToString(digest[:]) + "\ngo_version=" + buildGo + "\n"
	// The linter helper judges the build Go against the fixture's Go directive.
	if err := write("go.mod", []byte("module fixture\n\ngo 1.27.0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := write(filepath.Join(installDir, "golangci-lint.receipt"), []byte(receipt), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "git", append([]string{"-C", root}, args...)...)
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("fixture git %v: %v %s", args, err, data)
		}
		return strings.TrimSpace(string(data))
	}
	git("init", "-q", "-b", "main")
	git("config", "user.name", "Fixture")
	git("config", "user.email", "fixture@example.invalid")
	git("config", "commit.gpgsign", "false")
	git("config", "core.hooksPath", ".githooks")
	if err := write("sample.go", []byte("package fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "sample.go")
	result := Run(t.Context(), Invocation{
		AdapterKind: "codex", Binary: "git", Dir: root, Args: []string{"commit", "-qm", "offline hook control"},
		EnvAllowlist: []string{"PATH", "TMPDIR", "XDG_CACHE_HOME"},
	})
	if result.Class != execproc.Success || result.Err != nil {
		t.Fatalf("commit/hook refused: %v %s", result.Err, result.Stderr)
	}
	if _, err := os.Stat(filepath.Join(root, "config-verified")); err != nil {
		t.Fatal("hook did not verify configuration", err)
	}
	t.Log("production pre-commit used shared config verification under launch env (fixture build tools)")

	// Seed on an ordinary branch, where additions under .weft/ are legal.
	if err := destination.Mkdir(".weft", 0700); err != nil {
		t.Fatal(err)
	}
	const workflow = ".weft/process.yaml"
	const other = ".weft/old.yaml"
	put := func(name, body string) {
		t.Helper()
		if err := write(name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		git("add", "--", name)
	}
	put(workflow, "initial")
	put(other, "obsolete")
	git("commit", "-qm", "seed configuration")
	git("switch", "-qc", "weft/lease/fixture")
	put(workflow, "regenerated")
	git("commit", "-qm", "update tracked workflow")
	if got := git("show", "HEAD:"+workflow); got != "regenerated" {
		t.Fatalf("tracked workflow edit lost: %q", got)
	}
	git("rm", "--", other)
	git("commit", "-qm", "remove tracked configuration")
	if got := git("ls-tree", "--name-only", "HEAD", "--", other); got != "" {
		t.Fatalf("tracked deletion lost: %s", got)
	}
	head := git("rev-parse", "HEAD")
	const added = ".weft/new.yaml"
	for _, kind := range []string{"addition", "copy", "rename"} {
		switch kind {
		case "addition":
			put(added, "fresh")
		case "copy":
			put(added, "regenerated")
		case "rename":
			git("mv", workflow, added)
		}
		cmd := exec.CommandContext(t.Context(), "git", "-C", root, "commit", "-qm", kind)
		data, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(data), "Lease commits cannot add paths under .weft/") {
			t.Fatalf("%s: expected lease refusal, got %v %s", kind, err, data)
		}
		if git("rev-parse", "HEAD") != head {
			t.Fatalf("%s changed HEAD", kind)
		}
		git("restore", "--staged", "--worktree", "--", workflow, added)
	}
}
