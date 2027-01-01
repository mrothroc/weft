package verification

import (
	"context"
	"encoding/hex"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"wefthq.dev/weft/core/execproc"
)

type testEntry struct {
	dir      string
	packages []string
}
type testPlan []testEntry

func (p testPlan) nested() bool { return len(p) > 0 && p[0].dir != "." }

func changedPackages(ctx context.Context, dir, baseCommit string, report *consumerReport) (testPlan, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()

	// A pinned object ID cannot be mistaken for a Git option or a moving ref.
	object, err := hex.DecodeString(baseCommit)
	if err != nil || (len(object) != 20 && len(object) != 32) {
		return nil, fmt.Errorf("verification requires a pinned base commit")
	}

	// A known empty diff must not trigger all binary consumers.
	paths := []string{}
	var inventoryErr error
	for _, args := range [][]string{
		{"diff", "--name-only", "-z", "--no-renames", baseCommit, "--"},
		{"ls-files", "--others", "--exclude-standard", "-z", "--"},
	} {
		result := runChecked(ctx, execproc.Spec{Dir: dir, Binary: "git", Args: args, WaitDelay: execproc.CLIWaitDelay})
		if isObservationError(result.Err) {
			return nil, result.Err
		}
		if !drained(ctx) {
			return nil, fmt.Errorf("verification process drain unconfirmed")
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if result.Err != nil || result.StdoutTruncated || (result.Stdout != "" && !strings.HasSuffix(result.Stdout, "\x00")) {
			inventoryErr = fmt.Errorf("incomplete git inventory")
		}
		files := strings.Split(result.Stdout, "\x00")
		paths = append(paths, files[:len(files)-1]...)
	}

	if report != nil && inventoryErr == nil {
		report.selectPaths(paths)
	}
	modules := newSelectionModules(dir)
	groups := map[string]map[string]bool{}
	if !modules.loadWork() {
		groups["."] = map[string]bool{"./...": true}
	}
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
		base := filepath.Base(file)
		dep := base == "go.mod" || base == "go.sum"
		if !dep && !strings.HasSuffix(file, ".go") {
			continue
		}
		candidate, fixture := testdataOwner(file)
		if !fixture {
			candidate = filepath.ToSlash(filepath.Dir(file))
		}
		owner, err := modules.owner(candidate, !fixture && base == "go.mod")
		if err != nil {
			return nil, err
		}
		wide := dep && !fixture
		if wide && owner == "." && workspaceMemberPinOnly(ctx, dir, baseCommit, file, memberSet()) {
			continue
		}
		if !wide && !modules.ownerHasGo(candidate) {
			wide = true
		}
		if groups[owner] == nil {
			groups[owner] = map[string]bool{}
		}
		if wide {
			groups[owner]["./..."] = true
			continue
		}
		rel, err := filepath.Rel(owner, candidate)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, unresolved(owner)
		}
		groups[owner][packageArg(filepath.ToSlash(rel))] = true
	}
	if inventoryErr != nil {
		for d := range groups {
			if d != "." {
				return nil, unresolved(d)
			}
		}
		return nil, inventoryErr
	}
	var plan testPlan
	dirs := slices.Sorted(maps.Keys(groups))
	if _, ok := groups["."]; ok {
		dirs = append(slices.DeleteFunc(dirs, func(d string) bool { return d == "." }), ".")
	}
	for _, d := range dirs {
		pkgs := slices.Sorted(maps.Keys(groups[d]))
		if groups[d]["./..."] {
			pkgs = []string{"./..."}
		}
		plan = append(plan, testEntry{d, pkgs})
	}
	return plan, nil
}

// packageArg renders a slash-separated candidate directory as a go test
// package argument relative to the invocation directory.
func packageArg(candidate string) string {
	if candidate == "." {
		return "."
	}
	return "./" + strings.TrimPrefix(candidate, "./")
}
