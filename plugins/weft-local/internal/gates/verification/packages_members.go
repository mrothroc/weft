package verification

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
	"wefthq.dev/weft/core/execproc"
)

// workspaceMembers returns the module paths of the go.work members that both
// the base commit and the working tree name. Any read or parse failure means
// no members, which keeps dependency changes on the full-suite path.
func workspaceMembers(ctx context.Context, dir, baseCommit string) map[string]struct{} {
	baseWork, ok := gitFileAt(ctx, dir, baseCommit, "go.work")
	if !ok {
		return nil
	}
	baseParsed, err := modfile.ParseWork("go.work", baseWork, nil)
	if err != nil {
		return nil
	}
	// Member files are read through the checkout root, so a use directory
	// that leaves the checkout yields no members.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer func() { _ = root.Close() }()
	workNow, err := root.ReadFile("go.work")
	if err != nil {
		return nil
	}
	nowParsed, err := modfile.ParseWork("go.work", workNow, nil)
	if err != nil {
		return nil
	}

	baseUses := make(map[string]struct{}, len(baseParsed.Use))
	for _, use := range baseParsed.Use {
		baseUses[use.Path] = struct{}{}
	}
	members := make(map[string]struct{})
	for _, use := range nowParsed.Use {
		if _, both := baseUses[use.Path]; !both {
			continue
		}
		path, ok := memberModulePath(root, use.Path)
		if !ok {
			return nil
		}
		members[path] = struct{}{}
	}
	return members
}

// memberModulePath reads the module line of the go.mod in a use directory.
func memberModulePath(root *os.Root, use string) (string, bool) {
	data, err := root.ReadFile(filepath.Join(filepath.FromSlash(use), "go.mod"))
	if err != nil {
		return "", false
	}
	parsed, err := modfile.Parse("go.mod", data, nil)
	if err != nil || parsed.Module == nil || parsed.Module.Mod.Path == "" {
		return "", false
	}
	return parsed.Module.Mod.Path, true
}

// gitFileAt returns the committed content of path, or false when Git cannot
// produce it.
func gitFileAt(ctx context.Context, dir, baseCommit, path string) ([]byte, bool) {
	result := runChecked(ctx, execproc.Spec{Dir: dir, Binary: "git", Args: []string{"show", baseCommit + ":" + path}, WaitDelay: execproc.CLIWaitDelay})
	if result.Err != nil || result.StdoutTruncated {
		return nil, false
	}
	return []byte(result.Stdout), true
}

// workspaceMemberPinOnly reports whether every added and removed line of file
// against baseCommit is a require entry for a workspace member module (go.mod)
// or a line whose first field is a workspace member module path (go.sum). Any
// other line, an added or deleted file, or any Git error reports false so the
// caller keeps the full-suite selection.
func workspaceMemberPinOnly(ctx context.Context, dir, baseCommit, file string, members map[string]struct{}) bool {
	if len(members) == 0 {
		return false
	}
	result := runChecked(ctx, execproc.Spec{Dir: dir, Binary: "git", Args: []string{
		"diff", "-U0", "--no-color", "--no-ext-diff", "--no-renames", baseCommit, "--", file,
	}, WaitDelay: execproc.CLIWaitDelay})
	if result.Err != nil || result.StdoutTruncated {
		return false
	}

	sum := filepath.Base(file) == "go.sum"
	sawChange := false
	for _, raw := range strings.Split(result.Stdout, "\n") {
		if strings.HasPrefix(raw, "--- ") || strings.HasPrefix(raw, "+++ ") {
			// An added or deleted file diffs against /dev/null, not a member pin.
			if strings.Contains(raw, "/dev/null") {
				return false
			}
			continue
		}
		var line string
		switch {
		case strings.HasPrefix(raw, "+"):
			line = raw[1:]
		case strings.HasPrefix(raw, "-"):
			line = raw[1:]
		default:
			continue
		}
		sawChange = true
		if sum {
			if !goSumLineIsMember(line, members) {
				return false
			}
		} else if !goModLineIsMemberRequire(line, members) {
			return false
		}
	}
	// An untracked file has no diff against baseCommit and must stay wide.
	return sawChange
}

func goSumLineIsMember(line string, members map[string]struct{}) bool {
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return false
	}
	_, ok := members[fields[0]]
	return ok
}

// goModLineIsMemberRequire reconstructs the line in a require context so a
// block entry and a single-line require are accepted, and requires every
// parsed requirement to name a member module.
func goModLineIsMemberRequire(line string, members map[string]struct{}) bool {
	if strings.TrimSpace(line) == "" {
		return false
	}
	header := "module example.invalid/synthetic\n\ngo 1.24.0\n\n"
	for _, body := range []string{
		"require (\n" + line + "\n)\n",
		line + "\n",
	} {
		parsed, err := modfile.Parse("go.mod", []byte(header+body), nil)
		if err != nil || len(parsed.Require) == 0 {
			continue
		}
		allMembers := true
		for _, require := range parsed.Require {
			if _, ok := members[require.Mod.Path]; !ok {
				allMembers = false
				break
			}
		}
		if allMembers {
			return true
		}
	}
	return false
}
