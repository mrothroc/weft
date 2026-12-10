package runtimepath

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestValidateCurrentForProjectPreservesRefusals(t *testing.T) {
	source := t.TempDir()
	projectGit(t, source, "init", "-q")
	t.Chdir(source)
	for _, name := range []string{"relative", "permissions", "symlink", "file", "checkout", "outside"} {
		t.Run(name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "pool")
			switch name {
			case "relative":
				root = "relative-runtime"
			case "permissions":
				if err := os.Mkdir(root, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(root, 0755); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Symlink(t.TempDir(), root); err != nil {
					t.Fatal(err)
				}
			case "file":
				if err := os.WriteFile(root, nil, 0600); err != nil {
					t.Fatal(err)
				}
			case "checkout":
				root = filepath.Join(source, "missing", "pool")
			}
			t.Setenv(Env, root)
			before, beforeErr := os.Lstat(root)
			want := func() error { _, err := ResolveForProject(t.Context(), root, "", source); return err }()
			got := ValidateCurrentForProject(t.Context())
			if (want == nil) != (got == nil) || want != nil && want.Error() != got.Error() {
				t.Fatalf("refusal changed: got=%v want=%v", got, want)
			}
			if name != "outside" && want == nil {
				t.Fatal("refusal control accepted invalid runtime")
			}
			after, afterErr := os.Lstat(root)
			if errors.Is(beforeErr, os.ErrNotExist) {
				if !errors.Is(afterErr, os.ErrNotExist) {
					t.Fatalf("pure preflight created runtime: %v", afterErr)
				}
			} else {
				if beforeErr != nil || afterErr != nil {
					t.Fatalf("stat: %v / %v", beforeErr, afterErr)
				}
				if !os.SameFile(before, after) || before.Mode() != after.Mode() || !before.ModTime().Equal(after.ModTime()) {
					t.Fatal("pure preflight changed existing runtime")
				}
			}
		})
	}
}

func TestValidateCurrentForProjectDefaultNeedsNoGit(t *testing.T) {
	t.Setenv(Env, "")
	t.Setenv("PATH", t.TempDir())
	if err := ValidateCurrentForProject(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestValidateCurrentForProjectCwdOrder(t *testing.T) {
	unavailable := errors.New("directory observation unavailable")
	calls := 0
	directory := func() (string, error) { calls++; return "", unavailable }
	t.Setenv(Env, "")
	if err := validateCurrentForProject(t.Context(), directory); err != nil || calls != 0 {
		t.Fatalf("default acquired a cwd dependency: calls=%d err=%v", calls, err)
	}
	t.Setenv(Env, "relative-runtime")
	err := validateCurrentForProject(t.Context(), directory)
	if err != unavailable || calls != 1 {
		t.Fatalf("cwd refusal lost precedence over invalid override: calls=%d err=%v", calls, err)
	}
}

func TestCapturedPreflightIgnoresLaterEnvironment(t *testing.T) {
	runtimeRoot := filepath.Clean(t.TempDir())
	t.Setenv(Env, runtimeRoot)
	// The owner validates explicit root permissions at use time.
	if err := os.Chmod(runtimeRoot, 0700); err != nil {
		t.Fatal(err)
	}
	inputs := Capture()
	t.Setenv(Env, "invalid-relative-runtime")
	if err := ValidateCurrentForProject(t.Context(), inputs); err != nil {
		t.Fatal(err)
	}
	if _, err := Current(); err == nil {
		t.Fatal("ambient invalid-root control was accepted")
	}
	want, err := inputs.Layout()
	if err != nil {
		t.Fatal(err)
	}
	got, err := Current(inputs)
	if err != nil || got != want {
		t.Fatalf("captured owner accessor changed: %+v %v", got, err)
	}
}
