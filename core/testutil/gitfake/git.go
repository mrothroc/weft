// Package gitfake supplies a logged Git executable without consulting host Git.
package gitfake

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/execproc"
)

type Git struct{ Path, Log string }

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

// New writes a bounded-test fake. Body handles operational arguments only.
func New(t testing.TB, version, body string) Git {
	t.Helper()
	g, _ := newGit(t)
	g.Write(t, version, body)
	return g
}

func newGit(t testing.TB) (Git, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell executable fixture")
	}
	dir := t.TempDir()
	return Git{filepath.Join(dir, "git"), filepath.Join(dir, "argv.log")}, dir
}

// MissingInterpreter creates a warmed fake whose interpreter can be repaired
// without modifying the Git executable or its stat identity.
func MissingInterpreter(t testing.TB, version, body string) (Git, string) {
	t.Helper()
	g, dir := newGit(t)
	g.Write(t, version, body)
	interpreter := filepath.Join(dir, "sh")
	// The fault-injection write is confined to this constructor's owned directory.
	if err := execproc.WriteExecutable(filepath.Join(dir, "git"), []byte(g.script(interpreter, version, body)), 0700); err != nil {
		t.Fatal(err)
	}
	return g, interpreter
}
func (g Git) Write(t testing.TB, version, body string) {
	t.Helper()
	script := g.script("/bin/sh", version, body)
	if err := execproc.WriteExecutable(g.Path, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, g.Path)
	cmd.Env = append(os.Environ(), "WEFT_FAKE_GIT_WARMUP=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("warm fake: %v %s", err, out)
	}
}
func (g Git) script(interpreter, version, body string) string {
	return "#!" + interpreter + "\n[ -z \"${WEFT_FAKE_GIT_WARMUP:-}\" ] || exit 0\nprintf '%s\\n' \"$*\" >> " + quote(g.Log) + "\nif [ \"$1\" = --version ]; then\n" + version + "\nexit\nfi\n" + body + "\n"
}

func Version(v string) string { return "printf '%s\\n' " + quote("git version "+v) }
func Print(s string) string   { return "printf '%s' " + quote(s) }
func (g Git) Args(t testing.TB) []string {
	t.Helper()
	b, err := os.ReadFile(g.Log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// Unavailable models lookup failure, non-executable selection, start failure, or
// removal of the selected executable during its version probe.
func Unavailable(t testing.TB, mode string) Git {
	t.Helper()
	g := New(t, Version("2.36.0"), "exit 99")
	var err error
	switch mode {
	case "absent":
		err = os.Remove(g.Path)
	case "nonexecutable":
		err = os.Chmod(g.Path, 0600)
	case "interpreter":
		err = execproc.WriteExecutable(g.Path, []byte("#!/weft-test/missing-interpreter\n"), 0700)
	case "removed":
		g.Write(t, "/bin/rm \"$0\"\n"+Version("2.36.0"), "exit 99")
	default:
		t.Fatalf("unknown unavailable Git mode %q", mode)
	}
	if err != nil {
		t.Fatal(err)
	}
	return g
}
