package verification

import (
	"context"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"wefthq.dev/weft/core/execproc"
)

func changedGoPackages(ctx context.Context, dir, baseCommit string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()

	// A pinned object ID cannot be mistaken for a Git option or a moving ref.
	object, err := hex.DecodeString(baseCommit)
	if err != nil || (len(object) != 20 && len(object) != 32) {
		return nil, fmt.Errorf("verification requires a pinned base commit")
	}

	var paths []string
	for _, args := range [][]string{
		{"diff", "--name-only", "-z", "--no-renames", baseCommit, "--"},
		{"ls-files", "--others", "--exclude-standard", "-z", "--"},
	} {
		result := runChecked(ctx, execproc.Spec{Dir: dir, Binary: "git", Args: args, WaitDelay: execproc.CLIWaitDelay})
		if result.Err != nil {
			return nil, result.Err
		}
		if result.StdoutTruncated {
			return nil, fmt.Errorf("git package selection truncated")
		}
		paths = append(paths, strings.Split(result.Stdout, "\x00")...)
	}

	packages := make(map[string]struct{})
	// Cache directory admission when several changed files share a package.
	dirOK := make(map[string]bool)
	for _, file := range paths {
		if file == "" {
			continue
		}

		// A dep bump that only touches go.mod / go.sum used to fall
		// through silently because the function only considered files
		// ending in `.go`. The result was that the gate skipped tests
		// on exactly the change class where a full-suite run matters
		// most. When go.mod or go.sum is in the diff, signal the
		// caller to run the full suite via the canonical `./...`
		// sentinel.
		base := filepath.Base(file)
		if base == "go.mod" || base == "go.sum" {
			return []string{"./..."}, nil
		}

		if !strings.HasSuffix(file, ".go") {
			continue
		}

		absDir := filepath.Join(dir, filepath.FromSlash(filepath.Dir(file)))
		ok, cached := dirOK[absDir]
		if !cached {
			info, statErr := os.Stat(absDir)
			ok = statErr == nil && info.IsDir()
			dirOK[absDir] = ok
		}
		if !ok {
			// Deleted or unreadable package directories cannot yield a safe narrow set.
			return []string{"./..."}, nil
		}

		pkg := filepath.ToSlash(filepath.Dir(file))
		if pkg == "." {
			pkg = "."
		} else {
			pkg = "./" + strings.TrimPrefix(pkg, "./")
		}
		packages[pkg] = struct{}{}
	}

	results := make([]string, 0, len(packages))
	for pkg := range packages {
		results = append(results, pkg)
	}
	sort.Strings(results)
	return results, nil
}
