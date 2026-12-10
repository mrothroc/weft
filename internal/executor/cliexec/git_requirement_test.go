package cliexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/core/testutil/gitfake"
	"wefthq.dev/weft/core/testutil/observefake"
)

func TestLaunchGitMinimum(t *testing.T) {
	for _, v := range []string{"2.35.0", "2.36.0", "2.39.5 (Apple Git-154)"} {
		t.Run(v, func(t *testing.T) {
			g := gitfake.New(t, gitfake.Version(v), "echo 'fatal: not a git repository (or any of the parent directories): .git' >&2; exit 128")
			t.Setenv("PATH", filepath.Dir(g.Path))
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, err := prepareLaunchEnvStarted(ctx, Invocation{Dir: t.TempDir()}, os.Environ(), time.Now())
			var e *gitcompat.RequirementError
			if v == "2.35.0" {
				if !errors.As(err, &e) || e.FoundVersion != "2.35.0" || e.RequiredVersion != "2.36.0" || e.Reason != "too_old" {
					t.Fatalf("%#v %v", e, err)
				}
				if len(g.Args(t)) != 1 {
					t.Fatal(g.Args(t))
				}
			} else if err != nil || len(g.Args(t)) != 2 {
				t.Fatalf("%v %v", err, g.Args(t))
			}
		})
	}
}

func TestLaunchPreparationDoesNotObserveVersionProbe(t *testing.T) {
	g := gitfake.New(t, gitfake.Version("2.36.0"), "echo 'fatal: not a git repository (or any of the parent directories): .git' >&2; exit 128")
	t.Setenv("PATH", filepath.Dir(g.Path))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	ctx, observer := observefake.WithContext(ctx)
	_, err := prepareLaunchEnvStarted(ctx, Invocation{Dir: t.TempDir()}, os.Environ(), time.Now())
	observer.AssertUnused(t)
	if err != nil {
		t.Fatal(err)
	}
	got := g.Args(t)
	if len(got) != 2 || got[0] != "--version" || got[1] != "rev-parse --absolute-git-dir" {
		t.Fatalf("want probe then repository discovery: %v", got)
	}
}
