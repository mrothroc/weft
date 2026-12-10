package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// resolveRoot picks the repository root. If the caller passes -root we
// honour it; otherwise we walk up from cwd looking for go.mod. This
// makes the tool runnable from any subdirectory under the repo while
// still keeping importer_dir paths repo-relative and stable.
func resolveRoot(explicit string) (string, error) {
	if explicit != "" {
		abs, err := filepath.Abs(explicit)
		if err != nil {
			return "", err
		}
		return abs, nil
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	dir := wd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no go.mod found from %s", wd)
		}
		dir = parent
	}
}

func splitNonEmpty(s, sep string) []string {
	parts := strings.Split(s, sep)
	out := parts[:0]
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}
