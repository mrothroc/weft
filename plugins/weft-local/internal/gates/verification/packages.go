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
	return changedPackages(ctx, dir, baseCommit, nil)
}
func changedPackages(ctx context.Context, dir, baseCommit string, report *consumerReport) ([]string, error) {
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

	if report != nil {
		report.selectPaths(paths)
	}
	packages := make(map[string]struct{})
	// Cache directory admission when several changed files share a package.
	dirOK := make(map[string]bool)
	// A go.work that cannot be read or parsed leaves module selection unsafe.
	modules := newSelectionModules(dir)
	if !modules.loadWork() {
		return []string{"./..."}, nil
	}
	// A change in a module outside the workspace refuses the whole selection:
	// one go test from the checkout root cannot load it, and no other
	// narrowing or widening result can repair that.
	outside := make(map[string]struct{})
	fullSuite := false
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
			owner, inTestdata := testdataOwner(file)
			if !inTestdata {
				// The checkout module's dependency graph cannot reach another
				// module, so a go.mod or go.sum outside the workspace refuses.
				if moduleDir, outsideWorkspace := modules.outside(filepath.ToSlash(filepath.Dir(file))); outsideWorkspace {
					outside[moduleDir] = struct{}{}
					continue
				}
				if !workspaceMemberPinOnly(ctx, dir, baseCommit, file, memberSet()) {
					fullSuite = true
				}
				continue
			}
			// A testdata fixture module is not part of the checkout module
			// graph; it selects its owner package like any testdata file.
			if !modules.ownerHasGo(owner) {
				fullSuite = true
				continue
			}
			if moduleDir, outsideWorkspace := modules.outside(owner); outsideWorkspace {
				outside[moduleDir] = struct{}{}
				continue
			}
			packages[packageArg(owner)] = struct{}{}
			continue
		}

		if !strings.HasSuffix(file, ".go") {
			continue
		}

		candidate := filepath.ToSlash(filepath.Dir(file))
		inTestdata := false
		if owner, ownerIsTestdata := testdataOwner(file); ownerIsTestdata {
			// Go never loads testdata as a package; the owner's tests run it.
			inTestdata = true
			candidate = owner
			if !modules.ownerHasGo(candidate) {
				fullSuite = true
				continue
			}
		}

		// Module membership is checked before directory admission so a deleted
		// file in an outside module still refuses rather than widening.
		if moduleDir, outsideWorkspace := modules.outside(candidate); outsideWorkspace {
			outside[moduleDir] = struct{}{}
			continue
		}
		if !inTestdata {
			absDir := filepath.Join(dir, filepath.FromSlash(filepath.Dir(file)))
			ok, cached := dirOK[absDir]
			if !cached {
				info, statErr := os.Stat(absDir)
				ok = statErr == nil && info.IsDir()
				dirOK[absDir] = ok
			}
			if !ok {
				// Deleted or unreadable package directories cannot yield a safe narrow set.
				fullSuite = true
				continue
			}
		}
		packages[packageArg(candidate)] = struct{}{}
	}

	if len(outside) > 0 {
		dirs := make([]string, 0, len(outside))
		for moduleDir := range outside {
			dirs = append(dirs, moduleDir)
		}
		sort.Strings(dirs)
		return nil, &EnvironmentError{Kind: moduleOutsideWorkspaceKind, Item: strings.Join(dirs, ", ")}
	}
	if fullSuite {
		return []string{"./..."}, nil
	}

	results := make([]string, 0, len(packages))
	for pkg := range packages {
		results = append(results, pkg)
	}
	sort.Strings(results)
	return results, nil
}

// packageArg renders a slash-separated candidate directory as a go test
// package argument relative to the checkout root.
func packageArg(candidate string) string {
	if candidate == "." {
		return "."
	}
	return "./" + strings.TrimPrefix(candidate, "./")
}
