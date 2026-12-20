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
	// Read the workspace member set only when a go.mod or go.sum is in the
	// diff, and at most once per call.
	var (
		members     map[string]struct{}
		membersRead bool
	)
	memberSet := func() map[string]struct{} {
		if !membersRead {
			members = workspaceMembers(ctx, dir, baseCommit)
			membersRead = true
		}
		return members
	}
	for _, file := range paths {
		if file == "" {
			continue
		}

		// A changed go.mod or go.sum normally selects the full suite
		// because the dependency graph can reach every package. A
		// workspace member pinned by version is the exception: the
		// workspace builds the member from its directory, so a require
		// version bump and the matching go.sum hashes change no compiled
		// code. Skip such a file and continue with the other paths; any
		// other change still selects `./...`.
		base := filepath.Base(file)
		if base == "go.mod" || base == "go.sum" {
			if !workspaceMemberPinOnly(ctx, dir, baseCommit, file, memberSet()) {
				return []string{"./..."}, nil
			}
			continue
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
