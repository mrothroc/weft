package executor

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagedProvisionUsesSharedSourceHeadResolver(t *testing.T) {
	source, err := managedSourceGuardBytes("workspace_worktree_managed.go")
	if err != nil {
		t.Fatal(err)
	}
	file, err := parser.ParseFile(token.NewFileSet(), "workspace_worktree_managed.go", source, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "Provision" {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			if ident, ok := n.(*ast.Ident); ok && ident.Name == "ResolveManagedSourceHead" {
				found = true
			}
			if lit, ok := n.(*ast.BasicLit); ok && lit.Value == `"HEAD^{commit}"` {
				t.Error("lease path must call ResolveManagedSourceHead, not its own rev-parse")
			}
			return true
		})
	}
	if !found {
		t.Fatal("lease path must call ResolveManagedSourceHead")
	}
}

func TestResolveManagedSourceHead(t *testing.T) {
	_, repo, _ := worktreeCharacterizationRepo(t)
	want := worktreeCharacterizationGit(t, repo, "rev-parse", "--verify", "HEAD^{commit}")
	got, err := ResolveManagedSourceHead(t.Context(), repo)
	if err != nil || got != want {
		t.Fatalf("managed source commit: got %q %v, want %q", got, err, want)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ResolveManagedSourceHead(ctx, repo); !errors.Is(err, context.Canceled) {
		t.Fatalf("source lookup ignored cancellation: %v", err)
	}
	unborn := t.TempDir()
	worktreeCharacterizationGit(t, unborn, "init")
	if _, err := ResolveManagedSourceHead(t.Context(), unborn); err == nil {
		t.Fatal("unborn source HEAD accepted")
	}
}

func TestManagedProvisionRechecksSourceHead(t *testing.T) {
	p, repo, base := managedWorktreeFixture(t)
	if _, err := ResolveManagedSourceHead(t.Context(), repo); err != nil {
		t.Fatal(err)
	}
	worktreeCharacterizationGit(t, repo, "symbolic-ref", "HEAD", "refs/heads/unborn")
	ws, err := p.Provision(t.Context(), ProvisionOpts{RunID: "fixture-run", TaskID: "changed-head", RepoURL: repo, Lease: managedTestLease().Ref})
	if err == nil || ws != nil {
		t.Fatalf("lease-time invalid HEAD admitted: workspace=%v err=%v", ws, err)
	}
	if entries, err := os.ReadDir(base); !os.IsNotExist(err) && (err != nil || len(entries) != 0) {
		t.Fatalf("invalid HEAD allocated runtime state: entries=%v err=%v", entries, err)
	}
}

func TestManagedSourceHeadCommand(t *testing.T) {
	source, err := managedSourceGuardBytes("workspace_worktree_source.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(source), `return managedGitRead(ctx, source, "rev-parse", "--verify", "HEAD^{commit}")`) {
		t.Fatal("shared source helper must retain exact HEAD commit lookup")
	}
}

func managedSourceGuardBytes(name string) ([]byte, error) {
	for _, flag := range strings.Fields(os.Getenv("GOFLAGS")) {
		if overlay, ok := strings.CutPrefix(flag, "-overlay="); ok {
			data, err := os.ReadFile(overlay) // #nosec G703 -- GOFLAGS identifies the explicit source overlay supplied by the test runner.
			if err != nil {
				return nil, err
			}
			var mapping struct{ Replace map[string]string }
			if err := json.Unmarshal(data, &mapping); err != nil {
				return nil, err
			}
			path, err := filepath.Abs(name)
			if err != nil {
				return nil, err
			}
			if replacement, ok := mapping.Replace[path]; ok {
				return os.ReadFile(replacement)
			}
		}
	}
	return os.ReadFile(name)
}

func TestManagedSourceHeadUnborn(t *testing.T) {
	for _, locale := range []string{"C", "de_DE.UTF-8"} {
		t.Run(locale, func(t *testing.T) {
			t.Setenv("LANG", locale)
			t.Setenv("LC_ALL", locale)
			unborn := t.TempDir()
			worktreeCharacterizationGit(t, unborn, "init")
			got, err := ManagedSourceHeadUnborn(t.Context(), unborn)
			if err != nil || !got {
				t.Fatalf("unborn branch not detected with locale %s: %v %v", locale, got, err)
			}
			_, repo, _ := worktreeCharacterizationRepo(t)
			for _, detached := range []bool{false, true} {
				if detached {
					worktreeCharacterizationGit(t, repo, "checkout", "--detach", "HEAD")
				}
				got, err := ManagedSourceHeadUnborn(t.Context(), repo)
				if err != nil || got {
					t.Fatalf("committed HEAD classified unborn (detached=%v): %v %v", detached, got, err)
				}
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if got, err := ManagedSourceHeadUnborn(ctx, unborn); got || !errors.Is(err, context.Canceled) {
				t.Fatalf("unborn probe ignored cancellation: %v %v", got, err)
			}
			if got, err := ManagedSourceHeadUnborn(t.Context(), t.TempDir()); got || err == nil {
				t.Fatalf("invalid repository classified unborn: %v %v", got, err)
			}
		})
	}
}
