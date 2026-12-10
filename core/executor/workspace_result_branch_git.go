package executor

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/core/gitcompat"
)

func compareRemoveResultBranch(ctx context.Context, common, branch, tip, target, targetOID string, recheck func() (string, error)) (string, error) {
	cmd := snapshotGitCommand(ctx, common, "update-ref", "--stdin", "-z")
	if err := gitcompat.CheckCommand(ctx, cmd); err != nil {
		return "ref_transaction_refused", err
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		return "ref_transaction_refused", err
	}
	defer func() { _ = in.Close() }()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return "ref_transaction_refused", err
	}
	defer func() { _ = out.Close() }()
	if err := cmd.Start(); err != nil {
		return "ref_transaction_refused", err
	}
	waited := false
	defer func() {
		if !waited {
			// EOF aborts an explicit transaction that has not been committed.
			_ = in.Close()
			_ = cmd.Wait()
		}
	}()
	replies := bufio.NewScanner(out)
	if _, err := fmt.Fprintf(in, "start\x00option no-deref\x00verify %s\x00%s\x00option no-deref\x00delete %s\x00%s\x00prepare\x00", target, targetOID, branch, tip); err != nil {
		return "ref_transaction_refused", err
	}
	if !resultBranchAck(replies, "start") || !resultBranchAck(replies, "prepare") {
		return "ref_transaction_refused", errors.New("git could not prepare the ref transaction; preview again to check both refs")
	}
	if reason, err := recheck(); err != nil {
		return reason, err
	}
	_, writeErr := io.WriteString(in, "commit\x00")
	closeErr := in.Close()
	ack := resultBranchAck(replies, "commit")
	waitErr := cmd.Wait()
	waited = true
	if writeErr != nil || closeErr != nil || !ack || waitErr != nil {
		return "removal_uncertain", errors.Join(errors.New("git did not confirm removal; read both refs before taking further action"), writeErr, closeErr, waitErr)
	}
	return "", nil
}

func resultBranchAck(replies *bufio.Scanner, phase string) bool {
	return replies.Scan() && replies.Text() == phase+": ok"
}

// Git 2.36's %(worktreepath) covers attached HEADs only. Read the registered
// checkout's operation markers as well, including detached rebase and bisect.
func resultBranchInProgress(ctx context.Context, worktree, common, branch string) (bool, error) {
	gitdir, shared, err := inspectCheckoutGitDirectories(ctx, worktree, func(ctx context.Context, root string, args ...string) (string, error) {
		raw, err := snapshotGitOutput(ctx, root, args...)
		return strings.TrimSuffix(string(raw), "\n"), err
	})
	if err != nil {
		return false, err
	}
	gitdir, err = filepath.EvalSymlinks(gitdir)
	if err != nil {
		return false, err
	}
	shared, err = filepath.EvalSymlinks(shared)
	if err != nil || shared != common || !pathInsideWorktree(common, gitdir) {
		return false, errors.Join(errors.New("worktree administration differs from the shared repository"), err)
	}
	root, err := os.OpenRoot(gitdir)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	short := strings.TrimPrefix(branch, "refs/heads/")
	markers := [...]struct{ path, active string }{
		{"rebase-merge/head-name", "rebase-merge"},
		{"rebase-apply/head-name", "rebase-apply"},
		{"BISECT_START", "BISECT_LOG"},
		{"rebase-merge/update-refs", ""},
	}
	for _, marker := range markers {
		body, err := readResultBranchMarker(root, marker.path)
		if err != nil {
			return false, err
		}
		if strings.TrimSpace(body) == "" && marker.active != "" {
			if err := checkResultBranchMissingMarker(root, marker.active); err != nil {
				return false, err
			}
		}
		for line := range strings.SplitSeq(body, "\n") {
			if line == branch || line == short {
				return true, nil
			}
		}
	}
	return false, nil
}

func checkResultBranchMissingMarker(root *os.Root, active string) error {
	if _, err := root.Lstat(active); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if active == "rebase-apply" {
		// Git am uses the same directory without a rebase branch marker.
		if applying, err := root.Lstat("rebase-apply/applying"); err == nil && applying.Mode().IsRegular() {
			return nil
		}
	}
	return errors.New("git checkout operation is missing its branch marker")
}

func readResultBranchMarker(root *os.Root, path string) (string, error) {
	info, err := root.Lstat(path)
	if os.IsNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	const limit = 64 << 10
	if !info.Mode().IsRegular() || info.Size() > limit {
		return "", errors.New("git checkout operation evidence is invalid")
	}
	file, err := root.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if len(data) > limit {
		return "", errors.New("git checkout operation evidence exceeded its read bound")
	}
	return string(data), err
}
