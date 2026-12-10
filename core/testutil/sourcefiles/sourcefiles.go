// Package sourcefiles lists working-tree source for repository guard tests.
package sourcefiles

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Go returns slash-separated paths relative to root for tracked Go files and
// untracked Go files admitted by Git's standard ignore rules. A tracked file
// deleted from the working tree has no current source to inspect.
func Go(t testing.TB, root string) []string {
	t.Helper()
	paths, err := listGo(t, root)
	if err != nil {
		t.Fatal(err)
	}
	return paths
}

func listGo(t testing.TB, root string) ([]string, error) {
	cmd := exec.CommandContext(t.Context(), "git", "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.go")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		var failure *exec.ExitError
		if errors.As(err, &failure) {
			return nil, fmt.Errorf("git ls-files in %s: %w: %s", root, err, failure.Stderr)
		}
		return nil, fmt.Errorf("git ls-files in %s: %w", root, err)
	}

	var paths []string
	for name := range strings.SplitSeq(string(out), "\x00") {
		if !strings.HasSuffix(name, ".go") {
			continue
		}
		info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(name)))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			paths = append(paths, name)
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("git ls-files in %s found no working-tree Go files", root)
	}
	slices.Sort(paths)
	return slices.Compact(paths), nil
}
