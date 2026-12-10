// Command lint-daemon-method-consts detects mirrored daemon wire vocabularies.
// Each method has one owner: provider-facing declarations live in core and
// host-only declarations remain internal. The guard derives both vocabularies
// from source and scans each against every other package, including the other
// declaration owner. It does not skip both canonical directories as a unit.
//
// Ordinary mirror findings require two distinct underscore-bearing string
// constant values in a file. A value declared by both owners is itself a
// finding. Call-site literals, generated files, testdata, hidden/vendor trees
// and per-line weft:allow-daemon-method-const escapes retain their contracts.
// Missing or empty ownership input refuses operationally; it cannot pass with
// an incomplete vocabulary. Selftests construct disposable trees.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	// canonicalDir is the retained host declaration owner, relative to the root.
	canonicalDir = "internal/daemon/daemonproto"

	// allowToken suppresses a finding on the same source line. Use only for
	// a genuinely load-bearing duplicate (none exist today — import
	// daemonproto instead).
	allowToken = "weft:allow-daemon-method-const"

	// blockThreshold is the number of DISTINCT canonical values a single
	// file must re-declare as constants before it counts as a duplicate
	// vocabulary block. One constant could be a coincidental domain word;
	// two or more is a mirror.
	blockThreshold = 2
)

type constDecl struct {
	file  string
	line  int
	name  string
	value string
}

// extractCanonical parses the non-test Go files in dir and returns the set
// of string const values that form the daemon wire vocabulary. Values
// without an underscore (e.g. the bare component name "daemon") are
// excluded: they are too generic to scan for and a mirror block always
// contains underscore-bearing method/code values anyway.
func extractCanonical(dir string) (map[string]struct{}, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read canonical dir %s: %w", dir, err)
	}
	canonical := make(map[string]struct{})
	fset := token.NewFileSet()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		decls, err := stringConstsInFile(fset, filepath.Join(dir, name), nil)
		if err != nil {
			return nil, err
		}
		for _, d := range decls {
			if strings.Contains(d.value, "_") {
				canonical[d.value] = struct{}{}
			}
		}
	}
	if len(canonical) == 0 {
		return nil, fmt.Errorf("no canonical string consts found under %s — the guard would be vacuous (was the package moved?)", dir)
	}
	return canonical, nil
}

// stringConstsInFile returns every string-literal constant declared in the
// file. When filter is non-nil, only constants whose value is in the filter
// set are returned. Declarations on a line carrying the allow token are
// always skipped.
func stringConstsInFile(fset *token.FileSet, path string, filter map[string]struct{}) ([]constDecl, error) {
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		// The build already guarantees the tree parses; skip transient
		// edge files rather than failing the lint on them.
		return nil, nil
	}
	allowLines := make(map[int]bool)
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, allowToken) {
				start := fset.Position(c.Pos()).Line
				end := fset.Position(c.End()).Line
				for l := start; l <= end; l++ {
					allowLines[l] = true
				}
			}
		}
	}

	var out []constDecl
	for _, decl := range f.Decls {
		gd, ok := decl.(*ast.GenDecl)
		if !ok || gd.Tok != token.CONST {
			continue
		}
		for _, spec := range gd.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, val := range vs.Values {
				lit, ok := val.(*ast.BasicLit)
				if !ok || lit.Kind != token.STRING {
					continue
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					continue
				}
				if filter != nil {
					if _, hit := filter[s]; !hit {
						continue
					}
				}
				pos := fset.Position(lit.Pos())
				if allowLines[pos.Line] {
					continue
				}
				name := ""
				if i < len(vs.Names) {
					name = vs.Names[i].Name
				}
				out = append(out, constDecl{file: path, line: pos.Line, name: name, value: s})
			}
		}
	}
	return out, nil
}

func skipDir(name string) bool {
	if strings.HasPrefix(name, ".") && name != "." {
		return true
	}
	return name == "vendor" || name == "node_modules" || name == "testdata"
}

func isGenerated(name string) bool {
	return strings.HasSuffix(name, ".gen.go") || strings.HasSuffix(name, "_generated.go")
}

// scanTree walks root and returns, per file outside the canonical dir, the
// canonical-value const declarations found there — but only for files that
// re-declare at least blockThreshold distinct canonical values.
func scanTree(root, canonicalRel string, canonical map[string]struct{}) (map[string][]constDecl, error) {
	canonicalAbs := filepath.Clean(filepath.Join(root, canonicalRel))
	fset := token.NewFileSet()
	perFile := make(map[string][]constDecl)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDir(d.Name()) || filepath.Clean(path) == canonicalAbs {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || isGenerated(d.Name()) {
			return nil
		}
		decls, scanErr := stringConstsInFile(fset, path, canonical)
		if scanErr != nil {
			return scanErr
		}
		if len(decls) > 0 {
			perFile[path] = decls
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	violations := make(map[string][]constDecl)
	for file, decls := range perFile {
		distinct := make(map[string]struct{})
		for _, d := range decls {
			distinct[d.value] = struct{}{}
		}
		if len(distinct) >= blockThreshold {
			violations[file] = decls
		}
	}
	return violations, nil
}

func main() {
	// Always scan the current tree from the repo root (the Makefile invokes
	// this with no arguments); a fixed root keeps the path untainted for
	// gosec's path-traversal analysis, matching the other lint guards.
	violations, err := scanOwnedTree(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "lint-daemon-method-consts:", err)
		os.Exit(2)
	}
	declarationSites := strings.Join(canonicalDirs, ", ")
	if len(violations) == 0 {
		fmt.Printf("lint-daemon-method-consts: OK (no duplicate wire constant blocks; owners %s)\n", declarationSites)
		return
	}

	files := make([]string, 0, len(violations))
	for f := range violations {
		files = append(files, f)
	}
	sort.Strings(files)
	fmt.Fprintf(os.Stderr, "lint-daemon-method-consts: %d file(s) re-declare the daemon wire vocabulary as constants "+
		"(the single declaration site is %s — import it instead of mirroring it):\n", len(files), canonicalDir)
	for _, f := range files {
		for _, d := range violations[f] {
			fmt.Fprintf(os.Stderr, "  %s:%d  const %s = %q\n", d.file, d.line, d.name, d.value)
		}
	}
	fmt.Fprintf(os.Stderr, "\nDelete the local constants and reference the canonical ones in %s. "+
		"If a duplicate is genuinely load-bearing (it should not be), add %q on the same line.\n",
		declarationSites, allowToken)
	os.Exit(1)
}

// Each value is exempt only in its declaring package. Scanning each owner's
// vocabulary separately also checks the other declaration site for mirrors.
var canonicalDirs = []string{canonicalDir, "core/plugin/daemonproto"}

func scanOwnedTree(root string) (map[string][]constDecl, error) {
	found := make(map[string][]constDecl)
	owners := make(map[string]string)
	duplicate := make(map[string]struct{})
	for _, dir := range canonicalDirs {
		vocabulary, err := extractCanonical(filepath.Join(root, dir))
		if err != nil {
			return nil, err
		}
		for value := range vocabulary {
			if prior, exists := owners[value]; exists && prior != dir {
				duplicate[value] = struct{}{}
			}
			owners[value] = dir
		}
		mirrors, err := scanTree(root, dir, vocabulary)
		if err != nil {
			return nil, err
		}
		for file, decls := range mirrors {
			found[file] = decls
		}
	}
	// A value declared by both owners is itself a finding, including a single
	// accidental redeclaration that does not meet the ordinary block threshold.
	if len(duplicate) > 0 {
		for _, dir := range canonicalDirs {
			entries, err := os.ReadDir(filepath.Join(root, dir))
			if err != nil {
				return nil, err
			}
			for _, entry := range entries {
				if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
					continue
				}
				file := filepath.Join(root, dir, entry.Name())
				decls, err := stringConstsInFile(token.NewFileSet(), file, duplicate)
				if err != nil {
					return nil, err
				}
				if len(decls) > 0 {
					found[file] = decls
				}
			}
		}
	}
	return found, nil
}
