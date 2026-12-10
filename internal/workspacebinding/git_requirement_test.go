package workspacebinding

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"wefthq.dev/weft/core/gitcompat"
	"wefthq.dev/weft/core/testutil/gitfake"
)

func TestGitRequirementBeforeOperation(t *testing.T) {
	for _, v := range []string{"2.35.0", "2.36.0", "2.39.5 (Apple Git-154)"} {
		t.Run(v, func(t *testing.T) {
			g := gitfake.New(t, gitfake.Version(v), gitfake.Print("/common\n"))
			t.Setenv("PATH", filepath.Dir(g.Path))
			out, err := gitCommonDirectory(t.TempDir())
			var e *gitcompat.RequirementError
			if v == "2.35.0" {
				if !errors.As(err, &e) || e.FoundVersion != "2.35.0" || e.RequiredVersion != "2.36.0" || e.Reason != "too_old" {
					t.Fatalf("%#v %v", e, err)
				}
				if len(g.Args(t)) != 1 {
					t.Fatal(g.Args(t))
				}
			} else if err != nil || string(out) != "/common\n" || len(g.Args(t)) != 2 {
				t.Fatalf("%s %v %v", out, err, g.Args(t))
			}
		})
	}
}

func TestBindingIdentityDoesNotCacheRequirementAcrossReplacement(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	g := gitfake.New(t, gitfake.Version("2.35.0"), gitfake.Print(root+"\n"))
	t.Setenv("PATH", filepath.Dir(g.Path))
	binding := Binding{Name: "minimum", Path: root}
	var e *gitcompat.RequirementError
	if _, _, err := BindingIdentity(binding); !errors.As(err, &e) {
		t.Fatal(err)
	}
	replacement := gitfake.New(t, gitfake.Version("2.36.0"), gitfake.Print(root+"\n"))
	if err := os.Rename(replacement.Path, g.Path); err != nil {
		t.Fatal(err)
	}
	if _, _, err := BindingIdentity(binding); err != nil {
		t.Fatalf("stale requirement refusal: %v", err)
	}
}

func TestGitUnavailablePreservesOperationalErrors(t *testing.T) {
	for _, mode := range []string{"absent", "nonexecutable", "interpreter", "removed"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			g := gitfake.Unavailable(t, mode)
			t.Setenv("PATH", filepath.Dir(g.Path))
			// The pre-branch helper returned this command's Output error directly.
			original := exec.Command("git", "-C", root, "rev-parse", "--path-format=absolute", "--git-common-dir")
			_, got := gitCommonDirectory(root)
			_, want := original.Output()
			if got == nil || want == nil || got.Error() != want.Error() {
				t.Fatalf("original error %v; got %v", want, got)
			}
			var requirement *gitcompat.RequirementError
			if errors.As(got, &requirement) || errors.Is(got, exec.ErrNotFound) != errors.Is(want, exec.ErrNotFound) || errors.Is(got, os.ErrNotExist) != errors.Is(want, os.ErrNotExist) || errors.Is(got, os.ErrPermission) != errors.Is(want, os.ErrPermission) {
				t.Fatalf("original error classification changed: want %v, got %v", want, got)
			}
		})
	}
}

// This caller has no context parameter. Pin its explicit Background construction
// as well as successful probing/operation, rather than inventing a new context API.
func TestGitCommonDirectoryUsesBackgroundContext(t *testing.T) {
	source, err := parser.ParseFile(token.NewFileSet(), "bindings.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	checks := 0
	ast.Inspect(source, func(node ast.Node) bool {
		spec, ok := node.(*ast.ValueSpec)
		if !ok || len(spec.Names) != 1 || spec.Names[0].Name != "gitCommonDirectory" {
			return true
		}
		ast.Inspect(spec, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			selector, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "CheckCommand" {
				return true
			}
			owner, ok := selector.X.(*ast.Ident)
			if !ok || owner.Name != "gitcompat" {
				return true
			}
			checks++
			if len(call.Args) != 2 {
				t.Fatal("unexpected CheckCommand arguments")
			}
			background, ok := call.Args[0].(*ast.CallExpr)
			if !ok || len(background.Args) != 0 {
				t.Fatal("checker context must be context.Background()")
			}
			selector, ok = background.Fun.(*ast.SelectorExpr)
			if !ok || selector.Sel.Name != "Background" {
				t.Fatal("checker context must be context.Background()")
			}
			owner, ok = selector.X.(*ast.Ident)
			if !ok || owner.Name != "context" {
				t.Fatal("checker context must be context.Background()")
			}
			return true
		})
		return false
	})
	if checks != 1 {
		t.Fatalf("want one explicitly unobserved checker call, got %d", checks)
	}
	g := gitfake.New(t, gitfake.Version("2.36.0"), gitfake.Print("/common\n"))
	t.Setenv("PATH", filepath.Dir(g.Path))
	out, err := gitCommonDirectory(t.TempDir())
	if err != nil || string(out) != "/common\n" {
		t.Fatalf("operation did not proceed: %q %v", out, err)
	}
	if got := g.Args(t); len(got) != 2 || got[0] != "--version" {
		t.Fatalf("want probe then operation: %v", got)
	}
}
