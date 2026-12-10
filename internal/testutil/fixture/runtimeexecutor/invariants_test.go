package runtimeexecutor_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/gosource"
)

func TestFixtureRuntimeExecutorStaysNeutral(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime caller failed")
	}
	dir := filepath.Dir(file)

	parts := []string{
		"Ta" + "sk",
		"Re" + "lease",
		"De" + "sign",
		"De" + "cision",
		"Pro" + "ject",
		"Ep" + "ic",
		"Jour" + "ney",
	}
	expr := regexp.MustCompile(`\b(` + strings.Join(parts, "|") + `)s?\b`)

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read dir: %v", err)
	}

	forbiddenImports := []string{
		"wefthq.dev/weft/internal/model",
		"wefthq.dev/weft/plugins/weft-local/storage",
		"wefthq.dev/weft/plugins/weft-local",
	}

	var violations []string
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		parsed, err := gosource.ParseFile(path, data)
		if err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for _, spec := range parsed.Imports {
			importPath := strings.Trim(spec.Path.Value, `"`)
			for _, forbidden := range forbiddenImports {
				if importPath == forbidden || strings.HasPrefix(importPath, forbidden+"/") {
					violations = append(violations, fmt.Sprintf("%s: imports %s", name, importPath))
				}
			}
		}

		data, err = gosource.MaskComments(path, data)
		if err != nil {
			t.Fatalf("mask comments %s: %v", path, err)
		}
		data = bytes.ReplaceAll(data, []byte("Task:"), []byte("____:"))
		if loc := expr.FindIndex(data); loc != nil {
			violations = append(violations, fmt.Sprintf("%s: %q", name, data[loc[0]:loc[1]]))
		}
	}
	if len(violations) > 0 {
		t.Fatalf("fixture runtimeexecutor has reserved vocabulary:\n  %s", strings.Join(violations, "\n  "))
	}
}
