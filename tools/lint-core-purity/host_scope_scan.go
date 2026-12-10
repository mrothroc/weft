package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
)

var hostScopeImportRoots = []string{"internal", "cmd", "core", "pkg", "tools", "test"}

// scanHostScopeImports has no path allowlist or inline exemption. In particular,
// a new host directory cannot evade the forbidden scope-contract import guard.
func scanHostScopeImports(root string) ([]violation, error) {
	var out []violation
	for _, dir := range hostScopeImportRoots {
		base := filepath.Join(root, dir)
		err := walkGoFiles(base, true, isProductionGoFile, func(path string) error {
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			for _, imp := range f.Imports {
				value, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					return err
				}
				if importPathMatchesRule(value, "wefthq.dev/weft/sdlc-contract/workspacescope") {
					out = append(out, violation{file: reportFile(root, path), line: fset.Position(imp.Pos()).Line, kind: "host-scope-interpretation", name: value, message: "scope contract belongs to plugins; host imports are forbidden"})
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

type scopeScanPackage struct {
	Dir, ImportPath, Export string
	GoFiles                 []string
}

// runHostScopeInterpretation uses the pinned Go driver's export data rather
// than an ambient importer cache. Compilation, parsing and type-check errors
// fail the guard. No extra analysis dependency or host runtime code is needed.
func runHostScopeInterpretation(root string) ([]violation, error) {
	root, err := canonicalScopePath(root)
	if err != nil {
		return nil, err
	}
	out, err := scanHostScopeImports(root)
	if err != nil {
		return nil, err
	}
	// Report a forbidden import before loading the package that imports it.
	if len(out) > 0 {
		return out, nil
	}
	dirs := map[string]bool{}
	targets := map[string]string{}
	checked := map[string]bool{}
	for _, path := range hostScopeInterpretationPaths {
		canonical, err := canonicalScopePath(filepath.Join(root, path))
		if err != nil {
			return nil, fmt.Errorf("scope coverage %s: %w", path, err)
		}
		if prior, ok := targets[canonical]; ok {
			return nil, fmt.Errorf("scope coverage duplicate identity: %s and %s", prior, path)
		}
		targets[canonical] = path
		dirs[filepath.Dir(path)] = true
	}
	patterns := make([]string, 0, len(dirs))
	for dir := range dirs {
		patterns = append(patterns, "./"+filepath.ToSlash(dir))
	}
	sort.Strings(patterns)
	args := append([]string{"list", "-export", "-deps", "-json"}, patterns...)
	cmd := exec.Command("go", args...)
	cmd.Dir = root
	raw, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("scope package export: %w: %s", err, exit.Stderr)
		}
		return nil, err
	}
	exports := map[string]string{}
	packages := map[string]scopeScanPackage{}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	for {
		var p scopeScanPackage
		if err := decoder.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			return nil, err
		}
		exports[p.ImportPath] = p.Export
		if p.Dir != "" {
			canonical, err := canonicalScopePath(p.Dir)
			if err != nil {
				return nil, err
			}
			packages[canonical] = p
		}
	}
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		name := exports[path]
		if name == "" {
			return nil, fmt.Errorf("scope dependency export missing: %s", path)
		}
		return os.Open(name)
	})
	for _, pattern := range patterns {
		dir, err := canonicalScopePath(filepath.Join(root, pattern))
		if err != nil {
			return nil, err
		}
		p, ok := packages[dir]
		if !ok {
			return nil, fmt.Errorf("scope package missing: %s", pattern)
		}
		var files []*ast.File
		for _, name := range p.GoFiles {
			f, err := parser.ParseFile(fset, filepath.Join(p.Dir, name), nil, 0)
			if err != nil {
				return nil, err
			}
			files = append(files, f)
		}
		info := &types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
		cfg := types.Config{Importer: imp, Sizes: types.SizesFor("gc", runtime.GOARCH)}
		if _, err := cfg.Check(p.ImportPath, fset, files, info); err != nil {
			return nil, fmt.Errorf("scope type-check %s: %w", p.ImportPath, err)
		}
		for _, f := range files {
			path, err := canonicalScopePath(fset.Position(f.Pos()).Filename)
			if err != nil {
				return nil, err
			}
			if target, ok := targets[path]; ok {
				out = append(out, checkHostScopeInterpretation(fset, f, info, target)...)
				checked[target] = true
			}
		}
	}
	for _, target := range hostScopeInterpretationPaths {
		if !checked[target] {
			return nil, fmt.Errorf("scope coverage budget file not checked: %s", target)
		}
	}
	return out, nil
}

func canonicalScopePath(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(absolute)
}
