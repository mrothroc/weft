package gitcompat

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/testutil/gitfake"
)

func TestCommandSelectedBinary(t *testing.T) {
	a := gitfake.New(t, gitfake.Version("2.36.0"), gitfake.Print("selected"))
	b := gitfake.New(t, gitfake.Version("2.35.0"), "exit 0")
	t.Setenv("PATH", filepath.Dir(a.Path))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "status")
	t.Setenv("PATH", filepath.Dir(b.Path))
	if err := CheckCommand(ctx, cmd); err != nil {
		t.Fatal(err)
	}
	out, err := cmd.Output()
	if err != nil || string(out) != "selected" {
		t.Fatalf("%s %v", out, err)
	}
	if len(a.Args(t)) != 2 || len(b.Args(t)) != 0 {
		t.Fatal("different binary checked or executed")
	}
}
func TestCommandErrDot(t *testing.T) {
	g := gitfake.New(t, gitfake.Version("2.36.0"), "exit 0")
	t.Chdir(filepath.Dir(g.Path))
	t.Setenv("PATH", ".")
	cmd := exec.CommandContext(t.Context(), "git", "status")
	if err := CheckCommand(t.Context(), cmd); err != nil {
		t.Fatalf("ErrDot lost: %v", err)
	}
	if _, err := cmd.Output(); !errors.Is(err, exec.ErrDot) {
		t.Fatalf("operational ErrDot lost: %v", err)
	}
	if len(g.Args(t)) != 0 {
		t.Fatal(g.Args(t))
	}
}
func TestProbeEnvironmentAndDirectory(t *testing.T) {
	g := gitfake.New(t, "[ \"$CHECK_GIT_ENV\" = expected ] && [ \"$PWD\" = \"$CHECK_GIT_DIR\" ] || exit 1\n"+gitfake.Version("2.36.0"), "exit 0")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), g.Path, "status")
	cmd.Dir = dir
	cmd.Env = []string{"CHECK_GIT_ENV=expected", "CHECK_GIT_DIR=" + dir}
	if err := CheckCommand(t.Context(), cmd); err != nil {
		t.Fatal(err)
	}
}
func TestInPlaceIdentityChange(t *testing.T) {
	g := gitfake.New(t, gitfake.Version("2.36.0"), "exit 0")
	if err := Check(t.Context(), g.Path, "", nil); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(g.Path)
	if err != nil {
		t.Fatal(err)
	}
	g.Write(t, gitfake.Version("2.35.0.vendor"), "exit 0")
	// An explicit mtime avoids filesystem timestamp-granularity assumptions.
	changed := before.ModTime().Add(time.Second)
	if err := os.Chtimes(g.Path, changed, changed); err != nil {
		t.Fatal(err)
	}
	var e *RequirementError
	if err := Check(t.Context(), g.Path, "", nil); !errors.As(err, &e) || e.Reason != "too_old" {
		t.Fatal(err)
	}
	if strings.Join(g.Args(t), ",") != "--version,--version" {
		t.Fatal(g.Args(t))
	}
}
func TestFailedProbeCached(t *testing.T) {
	for _, body := range []string{gitfake.Print("secret"), "exit 1"} {
		g := gitfake.New(t, body, "exit 0")
		for range 3 {
			var e *RequirementError
			if err := Check(t.Context(), g.Path, "", nil); !errors.As(err, &e) {
				t.Fatal(err)
			}
		}
		if len(g.Args(t)) != 1 {
			t.Fatal(g.Args(t))
		}
	}
}

func TestSelectedUnavailableDefersToOperationalCommand(t *testing.T) {
	for _, mode := range []string{"removed", "nonexecutable", "interpreter"} {
		t.Run(mode, func(t *testing.T) {
			g := gitfake.New(t, gitfake.Version("2.36.0"), "exit 99")
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, g.Path, "status")
			original := exec.CommandContext(ctx, g.Path, "status")
			var err error
			switch mode {
			case "removed":
				err = os.Remove(g.Path)
			case "nonexecutable":
				err = os.Chmod(g.Path, 0600)
			case "interpreter":
				err = os.WriteFile(g.Path, []byte("#!/weft-test/missing-interpreter\n"), 0700)
			}
			if err != nil {
				t.Fatal(err)
			}
			if err := CheckCommand(ctx, cmd); err != nil {
				t.Errorf("checker took ownership of unavailable Git: %v", err)
			}
			_, got := cmd.Output()
			_, want := original.Output()
			if got == nil || want == nil || got.Error() != want.Error() {
				t.Fatalf("operational error changed: want %v got %v", want, got)
			}
		})
	}
}
