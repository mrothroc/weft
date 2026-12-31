package executor

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"wefthq.dev/weft/core/gitcompat"
)

func snapshotGitCommand(ctx context.Context, root string, args ...string) *exec.Cmd {
	prefix := []string{"-c", "core.hooksPath=" + os.DevNull, "-c", "commit.gpgsign=false",
		"-c", "maintenance.auto=false", "-c", "gc.auto=0", "-c", "submodule.recurse=false",
		"--literal-pathspecs"}
	cmd := discardGitCommand(ctx, root, append(prefix, args...)...)
	cmd.Env = append(cmd.Env, "GIT_GRAFT_FILE="+os.DevNull)
	return cmd
}

func snapshotGit(ctx context.Context, root, index string, input []byte, args ...string) ([]byte, error) {
	cmd := snapshotGitCommand(ctx, root, args...)
	if index != "" {
		cmd.Env = append(cmd.Env, "GIT_INDEX_FILE="+index)
	}
	return runSnapshotGit(ctx, cmd, input, args[0])
}

func snapshotGitOutput(ctx context.Context, root string, args ...string) ([]byte, error) {
	return snapshotGit(ctx, root, "", nil, args...)
}

func runSnapshotGit(ctx context.Context, cmd *exec.Cmd, input []byte, operation string) ([]byte, error) {
	if err := gitcompat.CheckCommand(ctx, cmd); err != nil {
		return nil, err
	}
	cmd.Stdin = bytes.NewReader(input)
	var out bytes.Buffer
	limit := &discardEvidenceBudget{Writer: &out, remaining: MaxWorkspaceDiscardEvidenceBytes}
	cmd.Stdout = limit
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("snapshot git %s: %w", operation, err)
	}
	if limit.exceeded {
		return nil, errDiscardEvidenceSize
	}
	return out.Bytes(), nil
}

func snapshotCommit(ctx context.Context, root string, permit UncommittedSnapshotPermit, parent, tree string) (string, error) {
	const identity = "Weft"
	const email = "snapshot@weft.invalid"
	runID := permit.binding.Run.RunID
	if runID == "" || len(runID) > 128 || strings.ContainsAny(runID, "\x00\r\n") {
		return "", ErrInvalidRunBinding
	}
	date := fmt.Sprintf("%d +0000", permit.at.Unix())
	cmd := snapshotGitCommand(ctx, root, "commit-tree", tree, "-p", parent)
	cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME="+identity, "GIT_AUTHOR_EMAIL="+email, "GIT_AUTHOR_DATE="+date,
		"GIT_COMMITTER_NAME="+identity, "GIT_COMMITTER_EMAIL="+email, "GIT_COMMITTER_DATE="+date)
	message := "Weft snapshot of uncommitted engine output\n\n" + snapshotTrailer + "\nWeft-Run-ID: " + runID + "\n"
	out, err := runSnapshotGit(ctx, cmd, []byte(message), "commit-tree")
	if err != nil {
		return "", err
	}
	oid := strings.TrimSpace(string(out))
	if !validResultObjectID(oid) {
		return "", errors.New("managed snapshot commit has no object ID")
	}
	return oid, nil
}

func (p *managedWorktreeProvisioner) snapshotRefLocked(ctx context.Context, ws *Workspace, common string, permit UncommittedSnapshotPermit) (WorkspaceResultRef, error) {
	var ref WorkspaceResultRef
	if err := permit.validate(ctx, ws); err != nil {
		return ref, err
	}
	record, err := managedWorkspaceIdentity(ws, p.lease.Ref)
	if err != nil {
		return ref, err
	}
	id := ws.ManagedIdentity
	if record.CommonDir != common || record.SourceRoot != filepath.ToSlash(ws.RepoURL) ||
		id.Lease != p.lease.Ref || id.RunID != ws.RunID || id.WorkspaceID != ws.ID || id.RootDir != ws.RootDir ||
		id.RepositoryCommonDir != common || id.Branch != "refs/heads/"+record.Branch || id.BaseCommit != record.BaseCommit ||
		record.ExternalEffectHeld() || record.ExternalEffect == nil || record.ExternalEffect.Status != "unchanged" {
		return ref, errors.New("managed snapshot acquisition or effect evidence changed")
	}
	sourceCommon, err := snapshotGitOutput(ctx, ws.RepoURL, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || strings.TrimSuffix(string(sourceCommon), "\n") != common {
		return ref, errors.New("managed snapshot source repository changed")
	}
	if err := checkEffectManifest(record); err != nil {
		return ref, err
	}
	checkout, err := inspectManagedCheckout(ctx, ws.RootDir, record.executionDir(), id.Branch, id.BaseCommit, true,
		func(ctx context.Context, root string, args ...string) (string, error) {
			data, err := snapshotGitOutput(ctx, root, args...)
			return strings.TrimSuffix(string(data), "\n"), err
		})
	if err != nil {
		return ref, err
	}
	registered, err := p.worktreeRegistered(ctx, record.executionDir(), ws.RootDir)
	if err != nil || !registered {
		return ref, errors.New("managed snapshot worktree registration unavailable")
	}
	ref = WorkspaceResultRef{RepositoryCommonDir: common, Branch: id.Branch, BaseCommit: id.BaseCommit, HeadCommit: checkout.head}
	if err := verifySnapshotTip(ctx, ref); err != nil {
		return ref, err
	}
	if _, err := snapshotGitOutput(ctx, common, "merge-base", "--is-ancestor", ref.BaseCommit, ref.HeadCommit); err != nil {
		return ref, errors.New("managed snapshot ref does not descend from the acquisition base")
	}
	return ref, nil
}

// SnapshotUncommitted publishes before disposition through the same managed
// owner and repository-then-record locks as checked cleanup.
func (p *managedWorktreeProvisioner) SnapshotUncommitted(ctx context.Context, ws *Workspace, permit UncommittedSnapshotPermit) (SnapshotObservation, error) {
	failed := SnapshotObservation{Status: SnapshotCaptureFailed}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.fleet != nil || p.lease == nil || ws == nil || ws.ManagedIdentity == nil ||
		p.lease.Ref != permit.binding.Lease || ws.RunID != permit.binding.Run.RunID ||
		ws.TaskID != permit.binding.TaskID || !pathInsideWorktree(p.baseDir, ws.RootDir) {
		return failed, ErrInvalidRunBinding
	}
	if err := permit.validate(ctx, ws); err != nil {
		return failed, err
	}
	if permit.used == nil || !permit.used.CompareAndSwap(false, true) {
		return failed, ErrInvalidRunBinding
	}
	common, err := p.commonDirectory(ctx, ws.RepoURL)
	if err != nil {
		return failed, err
	}
	if err := checkDiscardGitLazyFetch(ctx, common); err != nil {
		return failed, err
	}
	unlock, err := lockWorktreeCommonDirectory(ctx, common)
	if err != nil {
		return failed, err
	}
	defer unlock()
	unlockRecord, err := lockWorktreeRecordDirectory(ctx, common, ws.ID)
	if err != nil {
		return failed, err
	}
	defer unlockRecord()
	ref, err := p.snapshotRefLocked(ctx, ws, common, permit)
	if err != nil {
		return failed, err
	}
	local := ref
	local.RepositoryCommonDir = ws.ManagedIdentity.executionDir()
	tree, status, err := buildUncommittedSnapshotTree(ctx, ws.RootDir, local)
	if err != nil || status != "" {
		return SnapshotObservation{Status: status}, err
	}
	oid, err := snapshotCommit(ctx, local.RepositoryCommonDir, permit, ref.HeadCommit, tree)
	if err != nil {
		return failed, err
	}
	if p.privateStore {
		if err := transferPack(ctx, local.RepositoryCommonDir, common, oid, ref.HeadCommit); err != nil {
			return failed, err
		}
	}
	current, err := p.snapshotRefLocked(ctx, ws, common, permit)
	if err != nil || current != ref {
		return failed, errors.Join(err, errors.New("managed snapshot ref changed before publication"))
	}
	if err := permit.validate(ctx, ws); err != nil {
		return failed, err
	}
	_, writeErr := snapshotGitOutput(ctx, common, "update-ref", "--no-deref", ref.Branch, oid, ref.HeadCommit)
	ref.HeadCommit = oid
	// If the command exited ambiguously, only exact readback can confirm it.
	// Reconciliation after the snapshot deadline is read-only and short.
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), snapshotReadbackBudget)
	defer cancel()
	if err := verifySnapshotTip(readCtx, ref); err != nil {
		return SnapshotObservation{Status: SnapshotPublicationUnconfirmed}, errors.Join(writeErr, err)
	}
	return SnapshotObservation{Ref: &ref, DeadlineExceeded: errors.Is(writeErr, context.DeadlineExceeded)}, nil
}
