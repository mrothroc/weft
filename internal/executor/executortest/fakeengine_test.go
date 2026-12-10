package executortest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestWriteFakeEngineWarmUpHasNoSideEffects(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	binary := filepath.Join(dir, "engine")
	WriteFakeEngine(t, binary, "#!/bin/sh\nset -eu\nprintf ran > \""+marker+"\"\nprintf body\n")
	assertWarmedFakeEngine(t, binary, marker)
}

func TestWriteFakeEngineInWritesInsideRoot(t *testing.T) {
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	if err := root.Mkdir("bin", 0o700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "ran")
	WriteFakeEngineIn(t, root, filepath.Join("bin", "codex"), "#!/bin/sh\nset -eu\nprintf ran > \""+marker+"\"\nprintf body\n")
	assertWarmedFakeEngine(t, filepath.Join(dir, "bin", "codex"), marker)

	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	failed := false
	func() {
		defer func() { _ = recover() }()
		WriteFakeEngineIn(&fatalRecorder{TB: t, failed: &failed}, root, filepath.Join("escape", "codex"), "#!/bin/sh\nprintf body\n")
	}()
	if !failed {
		t.Fatal("a name that escapes the root through a symlink was written")
	}
	if _, err := os.Stat(filepath.Join(outside, "codex")); !os.IsNotExist(err) {
		t.Fatalf("fake engine landed outside the root: stat err=%v", err)
	}
}

func assertWarmedFakeEngine(t *testing.T, binary, marker string) {
	t.Helper()
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("warm-up executed the fake engine body: marker stat err=%v", err)
	}
	version, err := exec.Command(binary, "--version").Output()
	if err != nil || string(version) != "codex-cli 0.172.0\n" {
		t.Fatalf("fake engine --version = %q, %v", version, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("version probe executed the fake engine body: marker stat err=%v", err)
	}
	out, err := exec.Command(binary).Output()
	if err != nil {
		t.Fatalf("fake engine run: %v", err)
	}
	if string(out) != "body" {
		t.Fatalf("fake engine output=%q, want body", out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("fake engine body did not run after warm-up: %v", err)
	}
}

func TestWithCodexVersionIsIdempotent(t *testing.T) {
	script := WithCodexVersion("#!/bin/sh\nprintf body\n")
	if got := WithCodexVersion(script); got != script {
		t.Fatalf("second version decoration changed the script: %q", got)
	}
}

func TestWriteFakeEngineRequiresShellScript(t *testing.T) {
	failed := false
	ft := &fatalRecorder{TB: t, failed: &failed}
	func() {
		defer func() { _ = recover() }()
		WriteFakeEngine(ft, filepath.Join(t.TempDir(), "engine"), "printf no-shebang\n")
	}()
	if !failed {
		t.Fatal("a script without a #!/bin/sh line was accepted; the warm-up guard could not be placed")
	}
}

// fatalRecorder turns Fatalf into a recorded failure plus panic so the caller
// can observe that WriteFakeEngine refused its input.
type fatalRecorder struct {
	testing.TB
	failed *bool
}

func (r *fatalRecorder) Helper() {}
func (r *fatalRecorder) Fatalf(format string, args ...any) {
	*r.failed = true
	panic(strings.TrimSpace(format))
}
