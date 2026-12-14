package m0source

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
)

// Keep dependency discovery off the scanner and pre-push paths. Package tests
// check both the manifest's imports and the actual dependency package clauses.
var thirdPartyNames = map[string]string{
	"github.com/google/uuid":     "uuid",
	"github.com/mattn/go-isatty": "isatty",
	"golang.org/x/sys/unix":      "unix",
	"golang.org/x/sys/windows":   "windows",
	"gopkg.in/yaml.v3":           "yaml",
	"modernc.org/sqlite":         "sqlite",
}

var majorVersion = regexp.MustCompile(`/v[0-9]+$`)

type importResolver struct {
	root    string
	modules map[string]string
	names   map[string]string
}

func workspaceModules(root string) (map[string]string, error) {
	filename := filepath.Join(root, "go.work")
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	work, err := modfile.ParseWork(filename, data, nil)
	if err != nil {
		return nil, err
	}
	if len(work.Use) == 0 {
		return nil, fmt.Errorf("M0 workspace has no modules: %s", filename)
	}
	modules := make(map[string]string)
	for _, use := range work.Use {
		if !filepath.IsLocal(use.Path) {
			return nil, fmt.Errorf("M0 workspace module outside repository: %q", use.Path)
		}
		dir := filepath.Join(root, use.Path)
		filename := filepath.Join(dir, "go.mod")
		data, err := os.ReadFile(filename)
		if err != nil {
			return nil, err
		}
		mod, err := modfile.Parse(filename, data, nil)
		if err != nil {
			return nil, err
		}
		if mod.Module == nil || modules[mod.Module.Mod.Path] != "" {
			return nil, fmt.Errorf("M0 missing or duplicate module in %s", filename)
		}
		modules[mod.Module.Mod.Path] = dir
	}
	return modules, nil
}

// A host-only build view misses packages used exclusively by other targets.
func workspacePackageName(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	var name string
	for _, entry := range entries {
		file := entry.Name()
		if entry.IsDir() || file[0] == '.' || file[0] == '_' || !strings.HasSuffix(file, ".go") || strings.HasSuffix(file, "_test.go") {
			continue
		}
		clause, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, file), nil, parser.PackageClauseOnly)
		if err != nil {
			return "", err
		}
		if clause.Name.Name == "main" {
			continue
		}
		if name != "" && name != clause.Name.Name {
			return "", fmt.Errorf("ambiguous package names in %s: %q and %q", dir, name, clause.Name.Name)
		}
		name = clause.Name.Name
	}
	if name == "" {
		return "", fmt.Errorf("no importable package in %s", dir)
	}
	return name, nil
}

func (r *importResolver) defaultName(p string) (string, error) {
	if err := module.CheckImportPath(p); err != nil {
		return "", err
	}
	first, _, _ := strings.Cut(p, "/")
	if !strings.Contains(first, ".") {
		return path.Base(majorVersion.ReplaceAllString(p, "")), nil
	}
	if r.modules == nil {
		modules, err := workspaceModules(r.root)
		if err != nil {
			return "", err
		}
		r.modules = modules
	}
	// Walk whole path components, most specific module first.
	for prefix := p; prefix != "."; prefix = path.Dir(prefix) {
		if dir, ok := r.modules[prefix]; ok {
			return workspacePackageName(filepath.Join(dir, p[len(prefix):]))
		}
	}
	if name := thirdPartyNames[p]; name != "" {
		return name, nil
	}
	return "", fmt.Errorf("unknown third-party import %q: add its package name to tools/m0source/imports.go or alias the import explicitly", p)
}

type fileImport struct {
	name string
	spec any
}

type fileImports []fileImport

func (r *importResolver) resolve(specs []*ast.ImportSpec) (fileImports, error) {
	imports := make(fileImports, 0, len(specs))
	for _, spec := range specs {
		p, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			return nil, err
		}
		name := r.names[p]
		switch {
		case p == "C":
			name = "_" // cgo is file-wide
		case spec.Name != nil:
			name = spec.Name.Name
		case name == "":
			name, err = r.defaultName(p)
			if err != nil {
				return nil, err
			}
			r.names[p] = name
		}
		imports = append(imports, fileImport{name, canonicalAST(reflect.ValueOf(spec))})
	}
	return imports, nil
}

func (imports fileImports) forNode(node ast.Node) []any {
	// Dot imports have no qualifier. Blank imports may register side effects.
	// Count shadowed qualifiers conservatively rather than guessing scope.
	used := map[string]bool{".": true, "_": true}
	for n := range ast.Preorder(node) {
		if selector, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := selector.X.(*ast.Ident); ok {
				used[id.Name] = true
			}
		}
	}
	selected := []any{}
	for _, imp := range imports {
		if used[imp.name] {
			selected = append(selected, imp.spec)
		}
	}
	return selected
}
