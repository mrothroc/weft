package cli

import (
	"bytes"
	"go/ast"
	"go/format"
	"go/parser"
	"go/token"
	"os"
	"runtime/debug"
	"strings"
	"testing"
)

// buildInfoReader returns a reader that reports a build whose main module has
// the given version.
func buildInfoReader(version string) func() (*debug.BuildInfo, bool) {
	return func() (*debug.BuildInfo, bool) {
		return &debug.BuildInfo{Main: debug.Module{Version: version}}, true
	}
}

// stubBuildInfo replaces the injected build-info source for one test.
func stubBuildInfo(t *testing.T, reader func() (*debug.BuildInfo, bool)) {
	t.Helper()
	original := readBuildInfo
	readBuildInfo = reader
	t.Cleanup(func() { readBuildInfo = original })
}

// stubVersion sets the -X linker version for one test.
func stubVersion(t *testing.T, version string) {
	t.Helper()
	original := Version
	Version = version
	t.Cleanup(func() { Version = original })
}

func TestEffectiveVersion(t *testing.T) {
	for _, tc := range []struct {
		name      string
		linker    string
		buildInfo func() (*debug.BuildInfo, bool)
		want      string
	}{
		{"ldflags wins", "v1.2.3", buildInfoReader("v9.9.9"), "v1.2.3"},
		{"module version", "dev", buildInfoReader("v0.13.0"), "v0.13.0"},
		{"devel", "dev", buildInfoReader("(devel)"), "dev"},
		{"empty module", "dev", buildInfoReader(""), "dev"},
		{"unavailable", "dev", func() (*debug.BuildInfo, bool) { return nil, false }, "dev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubVersion(t, tc.linker)
			stubBuildInfo(t, tc.buildInfo)
			if got := effectiveVersion(); got != tc.want {
				t.Fatalf("effectiveVersion() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestVersionSurfacesReadEffectiveVersion proves that --version and `weft
// version` report the one effective version, and guards the MCP call sites by
// parsing root.go rather than through seams. The build-info reader is injected
// so no real go-install binary is needed.
func TestVersionSurfacesReadEffectiveVersion(t *testing.T) {
	stubVersion(t, "dev")
	stubBuildInfo(t, buildInfoReader("v7.7.7"))

	// --version via the root command.
	var flagOut bytes.Buffer
	rootCmd.SetOut(&flagOut)
	rootCmd.SetArgs([]string{"--version"})
	refreshRootVersion()
	err := rootCmd.Execute()
	rootCmd.SetArgs(nil)
	rootCmd.SetOut(nil)
	_ = rootCmd.Flags().Set("version", "false")
	if err != nil {
		t.Fatalf("root --version: %v", err)
	}
	if got, want := flagOut.String(), "weft version v7.7.7\n"; got != want {
		t.Fatalf("--version output = %q, want %q", got, want)
	}

	// `weft version`.
	var versionOut bytes.Buffer
	versionCmd.SetOut(&versionOut)
	versionCmd.Run(versionCmd, nil)
	versionCmd.SetOut(nil)
	if got, want := versionOut.String(), "weft version v7.7.7\n"; got != want {
		t.Fatalf("version command output = %q, want %q", got, want)
	}

	// Every MCP entry point in root.go must pass effectiveVersion().
	for _, entry := range []string{"RunDocsOnly", "RunDegraded", "RunWithOwnershipAwareTools"} {
		assertMCPCallUsesEffectiveVersion(t, entry)
	}
	assertNoDirectVersionReads(t)
}

// assertMCPCallUsesEffectiveVersion parses internal/cli/root.go and asserts
// that the named MCP entry point is called with effectiveVersion() as its
// version argument.
func assertMCPCallUsesEffectiveVersion(t *testing.T, called string) {
	t.Helper()
	fs := token.NewFileSet()
	file, err := parser.ParseFile(fs, "root.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		selector, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || selector.Sel.Name != called {
			return true
		}
		found = true
		versionArg := false
		for _, arg := range call.Args {
			var text bytes.Buffer
			if err := format.Node(&text, fs, arg); err != nil {
				t.Fatal(err)
			}
			if text.String() == "effectiveVersion()" {
				versionArg = true
			}
		}
		if !versionArg {
			t.Errorf("%s call does not pass effectiveVersion() as its version argument", called)
		}
		return true
	})
	if !found {
		t.Fatalf("no call to %s found in root.go", called)
	}
}

// assertNoDirectVersionReads asserts that no production file in internal/cli
// other than version.go reads the Version linker variable directly; every call
// site uses effectiveVersion(). Test files may assign Version to pin the -X
// value, and a selector such as rootCmd.Version is a field, not the variable.
func assertNoDirectVersionReads(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name == "version.go" {
			continue
		}
		fs := token.NewFileSet()
		file, err := parser.ParseFile(fs, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		// Identifiers that name a field or composite-literal key, not the
		// package variable; selectors are field reads too.
		nonReads := map[*ast.Ident]bool{}
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.Field:
				for _, id := range node.Names {
					nonReads[id] = true
				}
			case *ast.KeyValueExpr:
				if id, ok := node.Key.(*ast.Ident); ok {
					nonReads[id] = true
				}
			case *ast.SelectorExpr:
				nonReads[node.Sel] = true
			}
			return true
		})
		ast.Inspect(file, func(n ast.Node) bool {
			id, ok := n.(*ast.Ident)
			if ok && id.Name == "Version" && !nonReads[id] {
				t.Errorf("%s reads the Version linker variable directly; use effectiveVersion()", name)
			}
			return true
		})
	}
}
