package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/core/testutil/gitfake"
	"wefthq.dev/weft/core/testutil/observefake"
)

func TestGitRequirementBeforeOperation(t *testing.T) {
	for _, v := range []string{"2.35.0", "2.36.0", "2.39.5 (Apple Git-154)"} {
		for _, boundary := range []string{"common", "registered", "managed-read", "graph", "snapshot"} {
			t.Run(v+"/"+boundary, func(t *testing.T) {
				root := t.TempDir()
				body := gitfake.Print(root + "\n")
				if boundary == "snapshot" {
					// No remotes: config's missing-key exit 1 is an empty destination set.
					body = "case \"$1\" in remote) exit 0;; config) exit 1;; esac\nexit 99"
				}
				g := gitfake.New(t, gitfake.Version(v), body)
				t.Setenv("PATH", filepath.Dir(g.Path))
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				var err error
				switch boundary {
				case "common":
					_, err = worktreeCommonDirectory(ctx, root)
				case "registered":
					_, err = worktreeRegistered(ctx, root, root)
				case "managed-read":
					_, err = managedGitRead(ctx, root, "rev-parse", "--path-format=absolute", "--git-path", "objects")
				case "graph":
					r := effectGraphReader{snapshot: &effectSnapshot{git: g.Path}}
					_, err = r.read(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
				case "snapshot":
					var s *effectSnapshot
					s, err = newEffectSnapshot(ctx, root, ExternalEffectCheckOptions{Timeout: 5 * time.Second})
					if s != nil {
						s.close()
					}
				}
				var e *gitcompat.RequirementError
				if v == "2.35.0" {
					if !errors.As(err, &e) || e.FoundVersion != "2.35.0" || e.RequiredVersion != "2.36.0" || e.Reason != "too_old" {
						t.Fatalf("%#v %v", e, err)
					}
					if got := g.Args(t); len(got) != 1 || got[0] != "--version" {
						t.Fatalf("operational git ran: %v", got)
					}
				} else {
					if err != nil {
						t.Fatal(err)
					}
					found := false
					for _, args := range g.Args(t) {
						if !strings.Contains(args, "--version") {
							found = true
						}
					}
					if !found {
						t.Fatalf("operation never ran: %v", g.Args(t))
					}
				}
			})
		}
	}
}

func TestGitUnavailablePreservesOperationalErrors(t *testing.T) {
	for _, mode := range []string{"absent", "nonexecutable", "interpreter", "removed"} {
		for _, boundary := range []string{"common", "registered", "managed-read", "graph", "snapshot"} {
			t.Run(mode+"/"+boundary, func(t *testing.T) {
				root := t.TempDir()
				g := gitfake.Unavailable(t, mode)
				t.Setenv("PATH", filepath.Dir(g.Path))
				ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
				defer cancel()
				// Build the original operation without a version check. For removed mode its
				// resolved Path is retained while the helper's probe removes that executable.
				args := []string{"-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir"}
				if boundary == "registered" {
					args = []string{"-C", root, "worktree", "list", "--porcelain", "-z"}
				}
				original := exec.CommandContext(ctx, "git", args...)
				var got error
				switch boundary {
				case "common":
					_, got = worktreeCommonDirectory(ctx, root)
				case "registered":
					_, got = worktreeRegistered(ctx, root, root)
				case "managed-read":
					_, got = managedGitRead(ctx, root, args[2:]...)
				case "graph":
					r := effectGraphReader{snapshot: &effectSnapshot{git: g.Path}}
					_, got = r.read(ctx, root, args[2:]...)
				case "snapshot":
					_, got = newEffectSnapshot(ctx, root, ExternalEffectCheckOptions{Timeout: 10 * time.Second})
				}
				// These are the original helper formats/classifications, applied to the raw
				// operational error, independently of the checker and its returned error.
				_, raw := original.Output()
				var want error
				switch boundary {
				case "common":
					want = fmt.Errorf("resolve git common directory: %w\n", raw)
				case "registered":
					want = fmt.Errorf("git worktree list: %w\n", raw)
				case "managed-read":
					want = fmt.Errorf("git rev-parse: %w\n", raw)
				case "graph":
					want = errors.New("git observation failed")
				case "snapshot":
					if mode == "absent" || mode == "nonexecutable" {
						want = errors.New("git executable unavailable")
					} else {
						want = errors.New("git observation failed")
					}
				}
				if raw == nil || got == nil || got.Error() != want.Error() {
					t.Fatalf("original error %v; got %v (raw %v)", want, got, raw)
				}
				var requirement *gitcompat.RequirementError
				if errors.As(got, &requirement) {
					t.Fatalf("unavailable Git became a version verdict: %v", got)
				}
				if errors.Is(got, exec.ErrNotFound) != errors.Is(want, exec.ErrNotFound) || errors.Is(got, os.ErrNotExist) != errors.Is(want, os.ErrNotExist) || errors.Is(got, os.ErrPermission) != errors.Is(want, os.ErrPermission) {
					t.Fatalf("original error classification changed: want %v, got %v", want, got)
				}
			})
		}
	}
}

// Every caller receives the run's observer capability, with a fresh executable
// identity so an earlier cache hit cannot hide a missing probe.
func TestGitChokepointsDoNotObserveVersionProbe(t *testing.T) {
	for _, boundary := range []string{"managed-read", "common", "registered", "snapshot", "graph"} {
		t.Run(boundary, func(t *testing.T) {
			root := t.TempDir()
			body := gitfake.Print(root + "\n")
			switch boundary {
			case "registered":
				body = gitfake.Print("worktree " + root + "\x00\x00")
			case "snapshot":
				body = "case \"$1\" in remote) exit 0;; config) exit 1;; esac\nexit 99"
			}
			g := gitfake.New(t, gitfake.Version("2.36.0"), body)
			t.Setenv("PATH", filepath.Dir(g.Path))
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			ctx, observer := observefake.WithContext(ctx)
			var err error
			switch boundary {
			case "managed-read":
				var out string
				out, err = managedGitRead(ctx, root, "rev-parse", "--path-format=absolute", "--git-path", "objects")
				if err == nil && out != root {
					t.Fatalf("managed read did not proceed: %q", out)
				}
			case "common":
				_, err = worktreeCommonDirectory(ctx, root)
			case "registered":
				var registered bool
				registered, err = worktreeRegistered(ctx, root, root)
				if err == nil && !registered {
					t.Fatal("worktree list did not proceed")
				}
			case "snapshot":
				var snapshot *effectSnapshot
				snapshot, err = newEffectSnapshot(ctx, root, ExternalEffectCheckOptions{Timeout: 5 * time.Second})
				if snapshot != nil {
					snapshot.close()
				}
			case "graph":
				reader := effectGraphReader{snapshot: &effectSnapshot{git: g.Path}}
				var out string
				out, err = reader.read(ctx, root, "rev-parse", "--path-format=absolute", "--git-common-dir")
				if err == nil && strings.TrimSpace(out) != root {
					t.Fatalf("graph read did not proceed: %q", out)
				}
			}
			observer.AssertUnused(t)
			if err != nil {
				t.Fatal(err)
			}
			if got := g.Args(t); len(got) < 2 || got[0] != "--version" {
				t.Fatalf("want version probe then operation: %v", got)
			}
		})
	}
}
