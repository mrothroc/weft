package main

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/tools/internal/lintwalk"
)

// inventory walks the requested directories and returns a fully sorted
// report. Sorting is enforced inside this function so callers (tests,
// the main binary, future consumers) all see the same ordering.
func inventory(root string, dirs []string) (report, error) {
	var direct, domain []entry

	for _, d := range dirs {
		full := filepath.Join(root, d)
		if _, err := os.Stat(full); err != nil {
			// Skip directories that don't exist on this branch. The
			// inventory tool must not break the build just because a
			// future refactor renamed a directory out from under it.
			continue
		}
		err := filepath.WalkDir(full, func(path string, de fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if de.IsDir() {
				// Shared predicate with lint-core-purity: the informational
				// inventory and the gating lints must agree on scan scope.
				if lintwalk.SkipDir(de.Name()) {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(path, ".go") {
				return nil
			}
			if strings.HasSuffix(path, "_test.go") {
				return nil
			}
			fileEntries, err := scanFile(root, path)
			if err != nil {
				return err
			}
			for _, e := range fileEntries {
				switch e.Category {
				case "direct_plugin_imports":
					direct = append(direct, e)
				case "domain_imports":
					domain = append(domain, e)
				}
			}
			return nil
		})
		if err != nil {
			return report{}, err
		}
	}

	sortEntries(direct)
	sortEntries(domain)

	return report{
		DirectPluginImports: direct,
		DomainImports:       domain,
	}, nil
}

// scanFile parses one Go source file and returns one entry for every
// import that matches a watched prefix. The function deliberately
// returns []entry rather than splitting into two slices so the sort
// step in inventory() is the single ordering authority.
func scanFile(root, path string) ([]entry, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}

	// Build a line->allow-reason map up front so each import lookup
	// is O(1). The same line-keyed shape lint-core-purity uses; here
	// we additionally record the reason for visibility.
	allowed := buildAllowedLines(fset, f)

	// Category-level markers (purity-allow:<category>:<reason>) exempt
	// every matching import in the file. The lint guard treats these
	// as file-wide, so the inventory must too — otherwise a file
	// using a category marker shows up as "unexempted" here while
	// the gating linter sees it as cleared.
	categoryReasons := buildCategoryAllowReasons(f)

	relPath, err := filepath.Rel(root, path)
	if err != nil {
		relPath = path
	}
	relPath = filepath.ToSlash(relPath)
	importerDir := filepath.ToSlash(filepath.Dir(relPath))

	var out []entry
	for _, spec := range f.Imports {
		raw := spec.Path.Value
		importPath := strings.Trim(raw, "`\"")
		category := classify(importPath)
		if category == "" {
			continue
		}
		pos := fset.Position(spec.Path.Pos())
		reason, has := allowed[pos.Line]
		if !has {
			// Fall back to a file-wide category-level marker.
			for _, cat := range allowCategoriesForBucket[category] {
				if r, ok := categoryReasons[cat]; ok {
					reason, has = r, true
					break
				}
			}
		}
		out = append(out, entry{
			Category:    category,
			ImporterDir: importerDir,
			File:        relPath,
			Line:        pos.Line,
			ImportPath:  importPath,
			HasAllow:    has,
			AllowReason: reason,
		})
	}
	return out, nil
}
