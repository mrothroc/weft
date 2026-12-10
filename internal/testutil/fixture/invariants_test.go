package fixture_test

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"wefthq.dev/weft/internal/testutil/gosource"
)

func TestFixtureIdentifiersStayNeutral(t *testing.T) {
	t.Helper()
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
		data, err = gosource.MaskComments(path, data)
		if err != nil {
			t.Fatalf("mask comments %s: %v", path, err)
		}
		if loc := expr.FindIndex(data); loc != nil {
			violations = append(violations, fmt.Sprintf("%s: %q", name, data[loc[0]:loc[1]]))
		}
	}
	if len(violations) > 0 {
		t.Fatalf("fixture package has reserved vocabulary:\n  %s", strings.Join(violations, "\n  "))
	}
}
