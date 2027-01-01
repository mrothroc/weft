package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func (p *managedWorktreeProvisioner) disposeFailedLeaseBranch(ctx context.Context, ws *Workspace, branch *failedLeaseBranch, disposition string) error {
	p.mu.Lock()
	defer p.mu.Unlock()

	id := branch.identity
	if !branch.authorized(ctx) || p.lease == nil || p.lease.Ref != id.Lease ||
		ws == nil || ws.Mode != ModeWorktree || ws.ID != id.WorkspaceID || !validManagedWorkspaceID(ws.ID) ||
		ws.RunID != id.RunID || ws.TaskID != branch.binding.TaskID ||
		ws.RootDir != id.RootDir || ws.RepoURL != branch.source ||
		(disposition != WorktreeCleanupReady && disposition != WorktreeInspectionOnly && disposition != WorktreeRecoveryUnsettled) {
		return errLeaseBranchRetained
	}
	common := id.RepositoryCommonDir
	group := filepath.Join(p.baseDir, fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(common)))))
	dir := filepath.Join(group, ws.ID)
	path := filepath.Join(dir, worktreeRecordFileName)
	branch.outcome.Reason = leaseBranchEvidenceUnavailable
	if ws.RootDir != filepath.Join(dir, "tree") {
		return errLeaseBranchRetained
	}
	unlockRepo, err := lockWorktreeCommonDirectory(ctx, common)
	if err != nil {
		return errors.Join(errLeaseBranchRetained, err)
	}
	defer unlockRepo()
	unlockRecord, err := lockWorktreeRecordDirectory(ctx, common, ws.ID)
	if err != nil {
		return errors.Join(errLeaseBranchRetained, err)
	}
	defer unlockRecord()

	canonical, err := canonicalWorktreePath(dir)
	info, statErr := os.Lstat(dir)
	if err != nil || canonical != filepath.ToSlash(dir) || statErr != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return errLeaseBranchRetained
	}
	record, err := readWorktreeRecord(path)
	if err != nil {
		return errors.Join(errLeaseBranchRetained, err)
	}
	ref, ok := record.LeaseReference()
	source, sourceErr := canonicalWorktreePath(ws.RepoURL)
	if !ok || ref != id.Lease || record.State != worktreeRecordReady ||
		record.WorkspaceID != ws.ID || record.RunID != ws.RunID || record.TaskID != ws.TaskID ||
		record.RootDir != ws.RootDir || record.CommonDir != common || sourceErr != nil || record.SourceRoot != source ||
		record.BaseCommit != id.BaseCommit || "refs/heads/"+record.Branch != id.Branch ||
		WorktreeRecordActivityStale(ws.RootDir) {
		return errLeaseBranchRetained
	}
	if _, err := os.Lstat(filepath.Join(dir, worktreeQuarantineFileName)); !os.IsNotExist(err) {
		return errLeaseBranchRetained
	}
	// Artifact recovery publishes this record's digest with the terminal
	// report. Keep its exact record so the disclosed recovery command works.
	if branch.artifactRecovery {
		branch.outcome.Reason = leaseBranchDispositionBlocked
		if disposition != WorktreeRecoveryUnsettled || record.RecoveryDisposition != WorktreeRecoveryUnsettled {
			return errLeaseBranchRetained
		}
		branch.outcome.State = "retained"
		return nil
	}
	reason := branch.blocker()
	if reason != leaseBranchDrainUnproven {
		reason = leaseBranchGitReason(ctx, *record, branch, reason)
	}
	if disposition != WorktreeCleanupReady {
		if reason == "" {
			reason = leaseBranchDispositionBlocked
		}
		return p.recordLeaseBranchRetention(ctx, path, record, branch, disposition, reason)
	}
	if record.RecoveryDisposition != WorktreeCleanupReady || record.LeaseBranchRetentionReason != "" {
		return errLeaseBranchRetained
	}
	if reason != "" {
		return errors.Join(errLeaseBranchRetained, p.recordLeaseBranchRetention(ctx, path, record, branch, WorktreeInspectionOnly, reason))
	}
	return p.deleteUnmovedLeaseBranchLocked(ctx, ws, branch, record, dir, group, path)
}

func leaseBranchGitReason(ctx context.Context, record WorktreeRecord, branch *failedLeaseBranch, blocker LeaseBranchRetentionReason) LeaseBranchRetentionReason {
	source := filepath.FromSlash(record.SourceRoot)
	common, err := snapshotGitOutput(ctx, source, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || strings.TrimSuffix(string(common), "\n") != record.CommonDir {
		return leaseBranchEvidenceUnavailable
	}
	root, err := canonicalWorktreePath(record.RootDir)
	if err != nil || root != filepath.ToSlash(record.RootDir) {
		return leaseBranchEvidenceUnavailable
	}
	ref := WorkspaceResultRef{RepositoryCommonDir: record.CommonDir, Branch: branch.identity.Branch, BaseCommit: record.BaseCommit}
	ref.HeadCommit, err = readDirectLeaseTip(ctx, ref)
	if err != nil || ref.HeadCommit == "" {
		return leaseBranchEvidenceUnavailable
	}
	marker, err := FindUncommittedSnapshot(ctx, ref)
	if err != nil {
		return leaseBranchSnapshotUnknown
	}
	if marker != "" {
		return UncommittedSnapshotReason
	}
	if snapshot := branch.finalizer.SnapshotObservation(); snapshot != nil &&
		(snapshot.Ref != nil || snapshot.Status == SnapshotPublicationUnconfirmed) {
		return leaseBranchSnapshotUnknown
	}
	if ref.HeadCommit != ref.BaseCommit {
		return leaseBranchHeadMoved
	}
	if blocker != "" {
		return blocker
	}

	if reason := leaseBranchHistoryReason(ctx, record, ref); reason != "" {
		return reason
	}
	if record.ExternalEffect == nil || record.ExternalEffect.Status != "unchanged" || record.ExternalEffectHeld() || record.EntryClosed {
		return leaseBranchEffectUnsettled
	}
	manifest, err := readEffectManifest(&record)
	if err != nil || manifest.Attempt != branch.binding.Run.Attempt {
		return leaseBranchEffectUnsettled
	}
	return leaseBranchCheckoutReason(ctx, record, ref)
}

func leaseBranchHistoryReason(ctx context.Context, record WorktreeRecord, ref WorkspaceResultRef) LeaseBranchRetentionReason {
	// A rewind or a detached commit can leave undelivered work at a clean base.
	for _, name := range []string{ref.Branch, "HEAD"} {
		log, err := snapshotGitOutput(ctx, record.RootDir, "reflog", "show", "--no-show-signature", "--format=%H", name)
		if err != nil || len(log) == 0 {
			return leaseBranchEvidenceUnavailable
		}
		for oid := range strings.SplitSeq(strings.TrimSuffix(string(log), "\n"), "\n") {
			if oid != ref.BaseCommit {
				return leaseBranchHeadMoved
			}
		}
	}
	return ""
}

func leaseBranchCheckoutReason(ctx context.Context, record WorktreeRecord, ref WorkspaceResultRef) LeaseBranchRetentionReason {
	return inspectLeaseCheckout(ctx, record, ref, false)
}

func inspectLeaseCheckout(ctx context.Context, record WorktreeRecord, ref WorkspaceResultRef, emptyDiscard bool) LeaseBranchRetentionReason {
	root := record.RootDir
	symbolic, err := snapshotGitOutput(ctx, root, "symbolic-ref", "HEAD")
	if err != nil || string(symbolic) != ref.Branch+"\n" {
		return leaseBranchCheckoutChanged
	}
	if err := checkDiscardEvidenceCheckout(ctx, record, ref); err != nil {
		return leaseBranchEvidenceUnavailable
	}
	index, err := snapshotGitOutput(ctx, root, "ls-files", "-v", "--stage", "-z")
	if err != nil {
		return leaseBranchEvidenceUnavailable
	}
	for entry := range bytes.SplitSeq(index, []byte{0}) {
		if len(entry) > 0 && (entry[0] == 'S' || (entry[0] >= 'a' && entry[0] <= 'z') || bytes.HasPrefix(entry, []byte("H 160000 "))) {
			return leaseBranchEvidenceUnavailable
		}
	}
	// snapshotGitCommand pins the graft file to the null device. Suppress
	// only the deprecation advice that this setting itself can trigger.
	cmd := snapshotGitCommand(ctx, root, "-c", "advice.graftFileDeprecated=false", "-c", "core.fileMode=true", "status", "--porcelain=v1", "-z",
		"--untracked-files=all", "--ignored=matching", "--ignore-submodules=none", "--no-renames")
	// Git may succeed after warning that a directory was skipped.
	var warnings bytes.Buffer
	if emptyDiscard {
		cmd.Stderr = &discardEvidenceBudget{Writer: &warnings, remaining: 4096}
	}
	status, err := runSnapshotGit(ctx, cmd, nil, "status")
	if err != nil || warnings.Len() != 0 {
		return leaseBranchEvidenceUnavailable
	}
	list, err := snapshotGitOutput(ctx, record.executionDir(), "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return leaseBranchEvidenceUnavailable
	}
	if len(status) != 0 || !worktreeHasAllocation(list, root, ref.Branch, emptyDiscard) || countLeaseBranchCheckouts(list, ref.Branch) != 1 {
		return leaseBranchCheckoutChanged
	}
	return ""
}

func worktreeHasAllocation(list []byte, root, branch string, requireUnlocked bool) bool {
	for entry := range strings.SplitSeq(string(list), "\x00\x00") {
		first, properties, _ := strings.Cut(entry, "\x00")
		if first == "worktree "+root && countLeaseBranchCheckouts([]byte(properties+"\x00"), branch) == 1 {
			if requireUnlocked {
				for field := range strings.SplitSeq(properties, "\x00") {
					if field == "locked" || strings.HasPrefix(field, "locked ") {
						return false
					}
				}
			}
			return true
		}
	}
	return false
}

func countLeaseBranchCheckouts(list []byte, branch string) int {
	total := 0
	for field := range bytes.SplitSeq(list, []byte{0}) {
		if string(field) == "branch "+branch {
			total++
		}
	}
	return total
}

func readDirectLeaseTip(ctx context.Context, ref WorkspaceResultRef) (string, error) {
	out, err := snapshotGitOutput(ctx, ref.RepositoryCommonDir, "for-each-ref",
		"--format=%(refname) %(objectname) %(symref)", "--", ref.Branch)
	if err != nil || len(out) == 0 {
		return "", err
	}
	head, ok := strings.CutPrefix(string(out), ref.Branch+" ")
	head = strings.TrimSuffix(head, " \n")
	if !ok || !validResultObjectID(head) {
		return "", errors.New("expected a direct lease ref")
	}
	return head, nil
}

func (p *managedWorktreeProvisioner) recordLeaseBranchRetention(ctx context.Context, path string, record *WorktreeRecord, branch *failedLeaseBranch, disposition string, reason LeaseBranchRetentionReason) error {
	if !branch.authorized(ctx) {
		return errLeaseBranchRetained
	}
	record.Version = WorktreeRecordVersion
	record.RecoveryDisposition = disposition
	record.LeaseBranchRetentionReason = reason
	branch.outcome.Reason = reason
	if err := p.persistRecord(path, *record); err != nil {
		branch.outcome.State = "unconfirmed"
		return err
	}
	branch.outcome.State = "retained"
	return nil
}

// The caller holds the repository and record locks from validation through CAS.
func (p *managedWorktreeProvisioner) deleteUnmovedLeaseBranchLocked(ctx context.Context, ws *Workspace, branch *failedLeaseBranch, record *WorktreeRecord, dir, group, path string) error {
	if !branch.authorized(ctx) || branch.blocker() != "" {
		branch.outcome.Reason = leaseBranchDispositionBlocked
		return errLeaseBranchRetained
	}
	if err := record.verifyPrivateDirs(); err != nil {
		return errors.Join(errLeaseBranchRetained, err)
	}
	if err := p.recordLeaseBranchRetention(ctx, path, record, branch, WorktreeInspectionOnly, leaseBranchDeleteUnconfirmed); err != nil {
		return errors.Join(errLeaseBranchRetained, err)
	}
	branch.outcome.State = "unconfirmed"
	if !branch.authorized(ctx) || branch.blocker() != "" {
		return errLeaseBranchRetained
	}
	if _, err := snapshotGitOutput(ctx, record.executionDir(), "worktree", "remove", "--", ws.RootDir); err != nil {
		return errors.Join(errLeaseBranchRetained, err)
	}
	if err := VerifyTeardown(ws.RootDir); err != nil {
		return errors.Join(errLeaseBranchRetained, err)
	}
	ref := WorkspaceResultRef{RepositoryCommonDir: record.CommonDir, Branch: branch.identity.Branch, BaseCommit: record.BaseCommit}
	list, err := snapshotGitOutput(ctx, record.executionDir(), "worktree", "list", "--porcelain", "-z")
	if err != nil || countLeaseBranchCheckouts(list, ref.Branch) != 0 ||
		bytes.Contains(list, []byte("worktree "+ws.RootDir+"\x00")) ||
		!branch.authorized(ctx) || branch.blocker() != "" {
		return errors.Join(errLeaseBranchRetained, err)
	}
	if record.PrivateStore {
		if err := verifyPrivateSourceRef(ctx, ref.RepositoryCommonDir, ref.Branch, ref.BaseCommit); err != nil {
			return errors.Join(errLeaseBranchRetained, err)
		}
	}
	_, deleteErr := snapshotGitOutput(ctx, ref.RepositoryCommonDir, "update-ref", "--no-deref", "-d", ref.Branch, ref.BaseCommit)
	head, readErr := readDirectLeaseTip(ctx, ref)
	if deleteErr == nil && readErr == nil && head == "" {
		branch.outcome.State, branch.outcome.Reason = LeaseBranchRemoved, ""
		return finalizeManagedRecord(dir, group, path, record)
	}
	if readErr == nil && head != "" && head != ref.BaseCommit && branch.authorized(ctx) {
		err := p.recordLeaseBranchRetention(ctx, path, record, branch, WorktreeInspectionOnly, leaseBranchRefChanged)
		return errors.Join(errLeaseBranchRetained, err)
	}
	return errors.Join(errLeaseBranchRetained, deleteErr, readErr)
}
