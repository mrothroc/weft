package authconfig

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"wefthq.dev/weft/internal/testutil/runtimeenv"
)

func TestMain(m *testing.M) { os.Exit(runtimeenv.Run(m.Run)) }

func TestTaskTokenDiagnosticsAvoidProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WEFT_BUNDLED_PLUGIN_CACHE", t.TempDir())
	profile := filepath.Join(home, "profile")
	if err := os.WriteFile(profile, []byte("synthetic-profile"), 0000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(profile, 0600) })
	t.Setenv("WEFT_AUTH_TOKEN_PATH", profile)
	t.Setenv("WEFT_TASK_TOKEN", "synthetic-task-token")
	var events []string
	restore := ObserveFileAccess(func(op, path string) { events = append(events, op+":"+path) })
	defer restore()
	diag := BuildDiagnostics(t.TempDir(), nil)
	if diag.AuthTokenPathState != nil || !diag.Environment["WEFT_TASK_TOKEN"] || len(diag.SuggestedRepairs) != 0 {
		t.Fatalf("task source probed profile or suggested repairs: %+v", diag)
	}
	for _, event := range events {
		if strings.HasSuffix(event, ":"+profile) {
			t.Fatalf("profile access: %s", event)
		}
	}
	if len(events) == 0 {
		t.Fatal("observer failed to observe config probes")
	}
	events = nil
	_, _ = readAuthFile(profile)
	_, _ = statAuthFile(profile)
	_ = access(profile, 4)
	for _, op := range []string{"read", "stat", "access"} {
		found := false
		for _, event := range events {
			found = found || event == op+":"+profile
		}
		if !found {
			t.Fatalf("unobserved %s", op)
		}
	}
}

func TestAuthFileAccessBoundary(t *testing.T) { checkAuthFileAccessBoundary(t, ".") }
func checkAuthFileAccessBoundary(t *testing.T, dir string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range files {
		base := filepath.Base(path)
		if strings.HasSuffix(base, "_test.go") || base == "file_access.go" || strings.HasPrefix(base, "access_") {
			continue
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			s, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := s.X.(*ast.Ident)
			if !ok {
				return true
			}
			if pkg.Name == "os" || pkg.Name == "syscall" {
				switch s.Sel.Name {
				case "ReadFile", "Open", "OpenFile", "Stat", "Lstat", "Access":
					t.Errorf("filesystem bypass in %s: %s.%s", path, pkg.Name, s.Sel.Name)
				}
			}
			return true
		})
	}
}

// Pin the inspected host consumers: these files configure, carry or display a
// profile path. Any new consumer requires reviewing its filesystem effects.
func TestHostProfileConsumerInventory(t *testing.T) {
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatal(err)
	}
	allowed := map[string]bool{"authconfig/snapshot.go": true, "authconfig/diagnostics.go": true, "authconfig/auth_runtime_config.go": true, "cli/auth.go": true, "plugin/plugin_env.go": true}
	source, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	err = fs.WalkDir(source.FS(), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" || d.Name() == "testutil" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := source.Open(path)
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(file)
		closeErr := file.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		text := string(data)
		if strings.Contains(text, "TokenPath") || strings.Contains(text, "auth.token_path") || strings.Contains(text, "WEFT_AUTH_TOKEN_PATH") {
			relative := filepath.ToSlash(path)
			if !allowed[relative] {
				t.Errorf("new host profile consumer %s requires file-access boundary review", relative)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
