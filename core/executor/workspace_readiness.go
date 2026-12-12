package executor

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var errManagedWorkspaceActivityStale = errors.New("managed workspace activity is stale")

// ValidateWorkspaceReadiness admits a successful workspace before root use or
// engine entry. Nonmanaged modes retain their own root contracts; managed checks
// depend only on existing Workspace, WorktreeRecord and LeaseRef primitives, not
// delivery identity/result fields. A missing record is never an opt-out.
func ValidateWorkspaceReadiness(ctx context.Context, ws *Workspace, lease LeaseRef, managed bool) error {
	if ws == nil {
		return errors.New("successful provisioning returned nil workspace")
	}
	if strings.TrimSpace(ws.RootDir) == "" {
		return errors.New("successful provisioning returned blank workspace root")
	}
	if !managed {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeLockTimeout)
	defer cancel()
	_, err := inspectManagedWorkspace(ctx, ws, lease, inspectReadiness)
	if reconcileStaleWorkspaceActivity(ctx, ws, lease, err, errManagedWorkspaceActivityStale) {
		_, err = inspectManagedWorkspace(ctx, ws, lease, inspectReadiness)
		if err == nil {
			logWorkspaceActivityReconciled(ctx, "readiness", ws)
		}
	}
	return err
}

// ValidateManagedWorkspaceIdentity checks the existing closed acquisition
// evidence in a forwarding wrapper. The producer owns full Git publication
// validation, and the runner repeats that validation immediately before entry.
func ValidateManagedWorkspaceIdentity(ws *Workspace, lease LeaseRef) error {
	if ws == nil {
		return errors.New("successful provisioning returned nil workspace")
	}
	if strings.TrimSpace(ws.RootDir) == "" {
		return errors.New("successful provisioning returned blank workspace root")
	}
	_, err := managedWorkspaceIdentity(ws, lease)
	return err
}
func managedWorkspaceIdentity(ws *Workspace, lease LeaseRef) (*WorktreeRecord, error) {
	if lease.Token == "" || lease.Generation == "" || !validManagedWorkspaceID(ws.ID) || ws.Mode != ModeWorktree || !filepath.IsAbs(ws.RootDir) || ws.RepoURL == "" {
		return nil, errors.New("managed workspace lacks complete acquisition identity")
	}
	root, err := canonicalWorktreePath(ws.RootDir)
	if err != nil {
		return nil, err
	}
	if filepath.FromSlash(root) != ws.RootDir {
		return nil, errors.New("managed workspace root changed canonical location")
	}
	stat, err := os.Lstat(ws.RootDir)
	if err != nil {
		return nil, err
	}
	if !stat.IsDir() || stat.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("managed workspace root is not a real directory")
	}
	dir := filepath.Dir(ws.RootDir)
	if filepath.Base(ws.RootDir) != "tree" || filepath.Base(dir) != ws.ID {
		return nil, errors.New("managed workspace root does not match its allocation")
	}
	record, err := readWorktreeRecord(filepath.Join(dir, worktreeRecordFileName))
	if err != nil {
		return nil, fmt.Errorf("managed workspace record: %w", err)
	}
	recordedLease, bound := record.LeaseReference()
	if !bound || recordedLease != lease || record.WorkspaceID != ws.ID || record.RootDir != ws.RootDir || record.TaskID != ws.TaskID || record.RunID != ws.RunID || record.State != worktreeRecordReady || record.EntryClosed || record.RecoveryDisposition == WorktreeInspectionOnly || record.RecoveryDisposition == WorktreeCleanupReady {
		return nil, errors.New("managed workspace record does not match ready acquisition")
	}
	if _, err := os.Lstat(filepath.Join(dir, worktreeQuarantineFileName)); !os.IsNotExist(err) {
		return nil, errors.New("managed workspace is quarantined or inaccessible")
	}
	if WorktreeRecordActivityStale(ws.RootDir) {
		return nil, errManagedWorkspaceActivityStale
	}
	if filepath.Base(filepath.Dir(dir)) != fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(record.CommonDir)))) {
		return nil, errors.New("managed workspace repository allocation mismatch")
	}
	if _, err := os.Stat(filepath.Join(ws.RootDir, ".git")); err != nil {
		return nil, fmt.Errorf("managed workspace Git marker: %w", err)
	}
	return record, nil
}
