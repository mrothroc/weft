package dispatch_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestDispatchDependencyBoundary(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, source, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate the dependency boundary test source")
	}
	cmd := exec.CommandContext(ctx, "go", "list", "-deps", "wefthq.dev/weft/internal/daemon/dispatch")
	cmd.Dir = filepath.Dir(source)
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("list dispatch production dependencies: %v\n%s", err, output)
	}
	for _, dependency := range strings.Fields(string(output)) {
		for _, forbidden := range []string{
			"wefthq.dev/weft/internal/plugin",
			"wefthq.dev/weft/internal/mcp",
			"wefthq.dev/weft/internal/cli",
			"wefthq.dev/weft/internal/app",
		} {
			if dependency == forbidden || strings.HasPrefix(dependency, forbidden+"/") {
				t.Errorf("dispatch dependency boundary violated: %s", dependency)
			}
		}
	}
}
