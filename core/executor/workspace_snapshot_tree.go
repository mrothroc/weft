package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const snapshotReadbackBudget = time.Second

type snapshotPath struct {
	name    string
	deleted bool
}

type snapshotFile struct {
	mode string
	sum  [sha256.Size]byte
}

func buildUncommittedSnapshotTree(ctx context.Context, root string, ref WorkspaceResultRef) (string, SnapshotStatus, error) {
	if err := checkDiscardEvidenceCheckout(ctx, managedSnapshotRecord(root, ref), ref); err != nil {
		return "", SnapshotCaptureFailed, err
	}
	parent, err := snapshotGitOutput(ctx, root, "ls-tree", "-r", "-z", ref.HeadCommit)
	if err != nil {
		return "", SnapshotCaptureFailed, err
	}
	index, err := snapshotGitOutput(ctx, root, "ls-files", "--stage", "-z")
	if err != nil {
		return "", SnapshotCaptureFailed, err
	}
	if err := checkSnapshotSubmodules(ctx, root, parent, index, 0); err != nil {
		return "", SnapshotCaptureFailed, err
	}
	status, paths, err := snapshotPaths(ctx, root, parent, index)
	if err != nil {
		return "", SnapshotCaptureFailed, err
	}
	if len(paths) == 0 {
		if len(status) != 0 {
			return "", SnapshotNoEligibleChanges, nil
		}
		return "", SnapshotClean, nil
	}
	scratch, err := os.MkdirTemp(filepath.Dir(root), ".snapshot-")
	if err != nil {
		return "", SnapshotCaptureFailed, err
	}
	defer func() { _ = os.RemoveAll(scratch) }()
	tree, err := stageSnapshotTree(ctx, root, filepath.Join(scratch, "index"), ref.HeadCommit, paths, parent, index, status)
	if err != nil {
		return "", SnapshotCaptureFailed, err
	}
	parentTree, err := snapshotGitOutput(ctx, root, "rev-parse", ref.HeadCommit+"^{tree}")
	if err != nil {
		return "", SnapshotCaptureFailed, err
	}
	if tree == strings.TrimSpace(string(parentTree)) {
		return "", SnapshotNoEligibleChanges, nil
	}
	return tree, "", nil
}

func managedSnapshotRecord(root string, ref WorkspaceResultRef) WorktreeRecord {
	return WorktreeRecord{RootDir: root, CommonDir: ref.RepositoryCommonDir,
		Branch: strings.TrimPrefix(ref.Branch, "refs/heads/"), BaseCommit: ref.BaseCommit}
}

func snapshotPaths(ctx context.Context, root string, parent, index []byte) ([]byte, []snapshotPath, error) {
	flags, err := snapshotGitOutput(ctx, root, "ls-files", "-v", "-z")
	if err != nil {
		return nil, nil, err
	}
	for flag := range bytes.SplitSeq(flags, []byte{0}) {
		if len(flag) != 0 && (flag[0] == 'S' || flag[0] >= 'a' && flag[0] <= 'z') {
			return nil, nil, errors.New("snapshot cannot inspect hidden index entries")
		}
	}
	parentModes := snapshotModes(parent)
	indexModes := snapshotModes(index)
	status, err := snapshotGitOutput(ctx, root, "status", "--porcelain=v1", "-z", "--untracked-files=all",
		"--ignore-submodules=none", "--no-renames")
	if err != nil {
		return nil, nil, err
	}
	var paths []snapshotPath
	positions := make(map[string]int)
	changed := 0
	for entry := range bytes.SplitSeq(status, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		changed++
		if len(entry) < 4 || entry[2] != ' ' || changed > snapshotEntryLimit {
			return nil, nil, errors.New("snapshot change inventory is malformed or exceeds its bound")
		}
		code, name := string(entry[:2]), string(entry[3:])
		if strings.Contains(code, "U") || code == "AA" || code == "DD" ||
			parentModes[name] == "160000" || indexModes[name] == "160000" || strings.HasSuffix(name, "/") {
			return nil, nil, errors.New("index conflict, embedded repository or submodule requires independent preservation")
		}
		if snapshotScratch(name, parentModes[name] != "") {
			continue
		}
		deleted := strings.Contains(code, "D")
		if i, seen := positions[name]; seen {
			paths[i].deleted = paths[i].deleted && deleted
		} else {
			positions[name] = len(paths)
			paths = append(paths, snapshotPath{name, deleted})
		}
	}
	return status, paths, nil
}

func snapshotModes(list []byte) map[string]string {
	modes := make(map[string]string)
	for entry := range bytes.SplitSeq(list, []byte{0}) {
		info, name, ok := bytes.Cut(entry, []byte{'\t'})
		mode, _, found := bytes.Cut(info, []byte{' '})
		if ok && found {
			modes[string(name)] = string(mode)
		}
	}
	return modes
}

func snapshotScratch(name string, parentTracked bool) bool {
	lower := strings.ToLower(name)
	if lower == ".pig-work" || strings.HasPrefix(lower, ".pig-work/") {
		return true
	}
	if lower != ".weft" && !strings.HasPrefix(lower, ".weft/") {
		return false
	}
	if !parentTracked {
		return true
	}
	part, _, _ := strings.Cut(strings.TrimPrefix(lower, ".weft/"), "/")
	switch part {
	case "artifacts", "run-sessions", "runtime", "cache":
		return true
	}
	leaf := filepath.Base(lower)
	return strings.HasSuffix(leaf, ".db") || strings.Contains(leaf, ".db-")
}

// Check local submodule configurations before status may consult them. A
// gitlink with no initialized checkout cannot run a worktree filter.
func checkSnapshotSubmodules(ctx context.Context, root string, parent, index []byte, depth int) error {
	modes := snapshotModes(parent)
	for name, mode := range snapshotModes(index) {
		if mode == "160000" {
			modes[name] = mode
		}
	}
	for name, mode := range modes {
		if mode != "160000" {
			continue
		}
		if !filepath.IsLocal(name) || filepath.ToSlash(filepath.Clean(name)) != name || depth >= 8 {
			return errors.New("snapshot submodule path cannot be verified")
		}
		dir := filepath.Join(root, name)
		if _, err := os.Lstat(filepath.Join(dir, ".git")); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return err
		}
		physical, err := filepath.EvalSymlinks(dir)
		if err != nil || physical != dir {
			return errors.New("snapshot submodule checkout changed location")
		}
		if err := checkDiscardGitLazyFetch(ctx, dir); err != nil {
			return err
		}
		_, err = snapshotGitOutput(ctx, dir, "config", "--name-only", "--get-regexp", `^filter\..*\.(clean|process)$`)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return errors.New("submodule clean or process filters cannot be inspected safely")
		}
		nested, err := snapshotGitOutput(ctx, dir, "ls-files", "--stage", "-z")
		if err != nil {
			return err
		}
		if err := checkSnapshotSubmodules(ctx, dir, nil, nested, depth+1); err != nil {
			return err
		}
	}
	return nil
}

func stageSnapshotTree(ctx context.Context, root, privateIndex, oldHead string, paths []snapshotPath, parent, index, status []byte) (string, error) {
	if _, err := snapshotGit(ctx, root, privateIndex, nil, "read-tree", oldHead); err != nil {
		return "", err
	}
	var updates bytes.Buffer
	files := make([]snapshotFile, 0, len(paths))
	remaining := int64(MaxWorkspaceDiscardEvidenceBytes)
	for _, path := range paths {
		file, data, err := readSnapshotFile(root, path, &remaining)
		if err != nil {
			return "", err
		}
		files = append(files, file)
		if file.mode == "" {
			fmt.Fprintf(&updates, "0 %s\t%s\x00", strings.Repeat("0", len(oldHead)), path.name)
			continue
		}
		blob, err := snapshotGitOutputWithInput(ctx, root, data)
		if err != nil {
			return "", err
		}
		fmt.Fprintf(&updates, "%s %s\t%s\x00", file.mode, blob, path.name)
	}
	if _, err := snapshotGit(ctx, root, privateIndex, updates.Bytes(), "update-index", "-z", "--index-info"); err != nil {
		return "", err
	}
	tree, err := snapshotGit(ctx, root, privateIndex, nil, "write-tree")
	if err != nil {
		return "", err
	}
	currentIndex, err := snapshotGitOutput(ctx, root, "ls-files", "--stage", "-z")
	if err != nil || !bytes.Equal(currentIndex, index) {
		return "", errors.New("index changed during snapshot capture")
	}
	currentStatus, _, err := snapshotPaths(ctx, root, parent, currentIndex)
	if err != nil || !bytes.Equal(currentStatus, status) {
		return "", errors.New("change inventory changed during snapshot capture")
	}
	remaining = MaxWorkspaceDiscardEvidenceBytes
	for i, path := range paths {
		current, _, err := readSnapshotFile(root, path, &remaining)
		if err != nil || current != files[i] {
			return "", errors.New("file changed during snapshot capture")
		}
	}
	oid := strings.TrimSpace(string(tree))
	if !validResultObjectID(oid) {
		return "", errors.New("managed snapshot tree has no object ID")
	}
	return oid, nil
}

func snapshotGitOutputWithInput(ctx context.Context, root string, data []byte) (string, error) {
	out, err := snapshotGit(ctx, root, "", data, "hash-object", "-w", "--no-filters", "--stdin")
	oid := strings.TrimSpace(string(out))
	if err == nil && !validResultObjectID(oid) {
		err = errors.New("managed snapshot blob has no object ID")
	}
	return oid, err
}

func readSnapshotFile(root string, path snapshotPath, remaining *int64) (snapshotFile, []byte, error) {
	var file snapshotFile
	var data bytes.Buffer
	budget := &discardEvidenceBudget{Writer: &data, remaining: *remaining}
	err := readDiscardUntracked(root, discardMember{PathBytes: []byte(path.name)}, func(member discardMember, copyContent func(io.Writer) error) error {
		file.mode = "100644"
		if member.Kind == "symlink" {
			file.mode = "120000"
		} else if member.Mode&0100 != 0 {
			file.mode = "100755"
		}
		return copyContent(budget)
	})
	if path.deleted && file.mode == "" && errors.Is(err, os.ErrNotExist) {
		return snapshotFile{}, nil, nil
	}
	if err != nil {
		return snapshotFile{}, nil, err
	}
	*remaining = budget.remaining
	file.sum = sha256.Sum256(data.Bytes())
	return file, data.Bytes(), nil
}
