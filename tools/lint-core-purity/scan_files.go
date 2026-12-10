package main

import (
	"fmt"
	"io/fs"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/tools/internal/lintwalk"
)

func isGoFile(path string) bool {
	return strings.HasSuffix(path, ".go")
}

func isGoTestFile(path string) bool {
	return strings.HasSuffix(path, "_test.go")
}

func isProductionGoFile(path string) bool {
	return isGoFile(path) && !isGoTestFile(path)
}

// walkGoFiles applies the same scope rules when validating and scanning roots.
// Configured roots must be directories and supply a file for the given scan.
func walkGoFiles(root string, required bool, matches func(string) bool, visit func(string) error) error {
	found := false
	// #nosec G703 -- root is a configured repo-relative scan entry (or an explicit -dir) resolved under repoRoot; the walk only reads.
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if lintwalk.SkipDir(entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if required && path == root {
			return fmt.Errorf("not a directory")
		}
		if !matches(path) {
			return nil
		}
		found = true
		return visit(path)
	})
	if err != nil {
		return fmt.Errorf("scan directory %s: %w", root, err)
	}
	if required && !found {
		return fmt.Errorf("scan directory %s contains no Go files for this scan", root)
	}
	return nil
}

func resolveScanDir(repoRoot, dir string) (string, error) {
	path := dir
	if !filepath.IsAbs(path) {
		path = filepath.Join(repoRoot, path)
	}
	root, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve dir %s: %w", dir, err)
	}
	return root, nil
}
