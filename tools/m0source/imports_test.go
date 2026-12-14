package m0source

import (
	"bytes"
	"encoding/json"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func visitManifestImports(t *testing.T, visit func(file, path string, explicit bool)) {
	t.Helper()
	inputs, _, err := ReadInputs("../..")
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range inputs {
		file, err := parser.ParseFile(token.NewFileSet(), input.Path, input.Data, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, spec := range file.Imports {
			p, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatal(err)
			}
			visit(input.Path, p, spec.Name != nil)
		}
	}
}

func TestM0ThirdPartyImportCoverage(t *testing.T) {
	modules, err := workspaceModules("../..")
	if err != nil {
		t.Fatal(err)
	}
	seen := false
	visitManifestImports(t, func(file, p string, explicit bool) {
		first, _, _ := strings.Cut(p, "/")
		if explicit || !strings.Contains(first, ".") {
			return
		}
		for prefix := range modules {
			if p == prefix || strings.HasPrefix(p, prefix+"/") {
				return
			}
		}
		seen = true
		if thirdPartyNames[p] == "" {
			t.Errorf("%s: missing third-party package name for %q", file, p)
		}
	})
	if !seen {
		t.Fatal("no unaliased third-party imports scanned")
	}
}

// Check real package clauses independently of scanner name resolution.
// Include foreign platforms even when go list cannot report a host Name.
func checkPackageClauses(t *testing.T, dir, path, want string) {
	t.Helper()
	if dir == "" {
		t.Fatalf("no source directory for %s", path)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || name[0] == '.' || name[0] == '_' {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.PackageClauseOnly)
		if err != nil {
			t.Fatal(err)
		}
		if file.Name.Name == "main" {
			continue
		}
		found = true
		if file.Name.Name != want {
			t.Fatalf("%s: expected %q, %s declares %q", path, want, name, file.Name.Name)
		}
	}
	if !found {
		t.Errorf("%s: no importable package in %s", path, dir)
	}
}

func TestM0ThirdPartyPackageNames(t *testing.T) {
	paths := slices.Sorted(maps.Keys(thirdPartyNames))
	if len(paths) == 0 {
		t.Fatal("empty third-party package name table")
	}
	args := []string{"list", "-mod=readonly", "-e", "-find", "-json=ImportPath,Dir", "--"}
	cmd := exec.CommandContext(t.Context(), "go", append(args, paths...)...)
	cmd.Dir = "../.."
	data, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]string{}
	dec := json.NewDecoder(bytes.NewReader(data))
	for {
		var pkg struct{ ImportPath, Dir string }
		if err := dec.Decode(&pkg); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		dirs[pkg.ImportPath] = pkg.Dir
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			checkPackageClauses(t, dirs[path], path, thirdPartyNames[path])
		})
	}
}

func TestM0StandardPackageNames(t *testing.T) {
	seen := map[string]bool{}
	resolver := importResolver{}
	visitManifestImports(t, func(_, p string, _ bool) {
		first, _, _ := strings.Cut(p, "/")
		if strings.Contains(first, ".") || p == "C" || seen[p] {
			return
		}
		seen[p] = true
		name, err := resolver.defaultName(p)
		if err != nil {
			t.Fatal(err)
		}
		checkPackageClauses(t, filepath.Join(runtime.GOROOT(), "src", p), p, name)
	})
}

func TestM0ImportAttribution(t *testing.T) {
	for _, tc := range []struct {
		name, from, to, declaration string
		used                        bool
	}{
		{"nested", `"time"`, `time "time"`, "var x = time.Now().UTC()", true},
		{"composite", `"gopkg.in/yaml.v3"`, `yaml "gopkg.in/yaml.v3"`, "var x = yaml.Node{}", true},
		{"version", `"math/rand/v2"`, `rand "math/rand/v2"`, "var x *rand.Rand", true},
		{"generic", `"io"`, `io "io"`, "type Box[T io.Reader] struct{ v T }", true},
		{"type argument", `"io"`, `io "io"`, "type Alias = Box[io.Reader]", true},
		{"receiver", `a "one"`, `a "two"`, "func (b Box[T]) run() a.Result { panic(0) }", true},
		{"repeated", `"os"`, `os "os"`, "var a, b = os.Stdin, os.Stdout", true},
		{"closure", `"os"`, `os "os"`, "var f = func(){ _ = os.Args }", true},
		{"const repeat", `"os"`, `os "os"`, "const (A = os.PathSeparator; B)", true},
		{"parameter shadows", `"os"`, `os "os"`, "func f(os T){ os.Close() }", true},
		{"local shadows", `"os"`, `os "os"`, "func f(){ os := T{}; os.Close() }", true},
		{"dot", `. "one"`, `. "two"`, "var x = 1", true},
		{"blank", `_ "one"`, `_ "two"`, "func f() {}", true},
		{"alias overrides", `a "os"`, `b "os"`, "func f(os T){ os.Close() }", false},
		{"field only", `"os"`, `os "os"`, "func f(x T){ x.os.Close() }", false},
		{"unrelated", `"gopkg.in/yaml.v3"`, `yaml "gopkg.in/yaml.v3"`, "func f(x T){ x.Close() }", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			derive := func(spec string) []Definition {
				src := "package fixture\nimport " + spec + "\n" + tc.declaration
				defs, err := Derive("../..", []Input{{Path: "source.go", Data: []byte(src)}})
				if err != nil || len(defs) == 0 {
					t.Fatalf("derive: %v, %v", defs, err)
				}
				return defs
			}
			before, after := derive(tc.from), derive(tc.to)
			for i, d := range before {
				if d.BodyDigest != after[i].BodyDigest || (d.Digest != after[i].Digest) != tc.used {
					t.Errorf("%s: import attribution mismatch, want used=%t", d.Symbol, tc.used)
				}
			}
		})
	}
}

func TestM0UnknownImportRefused(t *testing.T) {
	input := Input{Path: "fixture/source.go", Data: []byte("package fixture\nimport \"example.org/lib\"\n")}
	defs, err := Derive("../..", []Input{input})
	for _, want := range []string{input.Path, "example.org/lib", "imports.go", "alias"} {
		if defs != nil || err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("missing refusal %q: %v, %v", want, defs, err)
		}
	}
	input.Data = []byte("package fixture\nimport lib \"example.org/lib\"\nvar x = lib.Value")
	if defs, err := Derive("../..", []Input{input}); err != nil || len(defs) != 1 {
		t.Fatalf("explicit alias: %v, %v", defs, err)
	}
}

func TestM0WorkspaceImport(t *testing.T) {
	root := t.TempDir()
	write := func(name, source string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("go.work", "go 1.27.0\nuse (\n .\n ./nested\n)\n")
	write("go.mod", "module example.org/root\n")
	write("nested/go.mod", "module example.org/root/v2\n")

	input := Input{Path: "fixture.go", Data: []byte("package fixture\nimport \"example.org/root/v2/pkg\"\nvar x=actual.Value\nvar y=pkg.Value")}
	if _, err := Derive(root, []Input{input}); err == nil {
		t.Error("accepted missing package")
	}
	write("nested/pkg/data_windows.go", "package actual\n")
	before, err := Derive(root, []Input{input})
	if err != nil {
		t.Fatal(err)
	}
	input.Data = bytes.Replace(input.Data, []byte("import "), []byte("import actual "), 1)
	after, err := Derive(root, []Input{input})
	if err != nil || len(before) != 2 || len(after) != 2 || before[0].Digest == after[0].Digest || before[1] != after[1] {
		t.Fatalf("expected only actual.Value to depend on import: %v", err)
	}
	write("nested/pkg/data_linux.go", "package other\n")
	if _, err := Derive(root, []Input{{Path: "fixture.go", Data: []byte("package fixture\nimport \"example.org/root/v2/pkg\"")}}); err == nil {
		t.Fatal("accepted ambiguous package")
	}
}
