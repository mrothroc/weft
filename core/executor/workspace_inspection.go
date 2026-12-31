package executor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

var errManagedResultActivityStale = errors.New("managed result activity record is stale")

type managedInspectionProfile uint8

const (
	inspectReadiness managedInspectionProfile = iota
	inspectResult
	inspectInvocation
	inspectResultReference
	inspectResultForUse
)

type managedWorkspaceInspection struct {
	Result *WorkspaceResultRef
	Dirty  bool
	Git    *ManagedWorkspaceGit
}

// inspectManagedWorkspace owns ready-acquisition Git inspection. It releases its
// one common-directory lock before returning facts; no caller callback runs here.
// Result inspection intentionally admits inspection dispositions and requires
// delivery identity; readiness instead accepts identity-only provisioners.
func inspectManagedWorkspace(ctx context.Context, ws *Workspace, lease LeaseRef, profile managedInspectionProfile) (managedWorkspaceInspection, error) {
	var result managedWorkspaceInspection
	var record *WorktreeRecord
	var err error
	delivery := profile != inspectReadiness
	resultOnly := profile == inspectResult || profile == inspectResultReference || profile == inspectResultForUse
	id := ws.ManagedIdentity
	if !resultOnly {
		record, err = managedWorkspaceIdentity(ws, lease)
		if err != nil {
			return result, err
		}
	}
	if delivery {
		if id == nil || lease.Token == "" || lease.Generation == "" || id.Lease != lease || id.RunID != ws.RunID || id.WorkspaceID != ws.ID || id.RootDir != ws.RootDir {
			return result, errors.New("managed result acquisition identity mismatch")
		}
		if resultOnly {
			root, err := canonicalWorktreePath(ws.RootDir)
			if err != nil {
				return result, err
			}
			if filepath.FromSlash(root) != ws.RootDir {
				return result, errors.New("managed result root changed canonical location")
			}
			stat, err := os.Lstat(ws.RootDir)
			if err != nil {
				return result, err
			}
			if !stat.IsDir() || stat.Mode()&os.ModeSymlink != 0 {
				return result, errors.New("managed result root is not a real directory")
			}
		}
	}
	if (id != nil && id.privateStore) || (record != nil && record.PrivateStore) {
		ctx = context.WithValue(ctx, privateGitKey{}, true)
	}
	repo := ws.RepoURL
	if delivery && !id.privateStore {
		repo = ws.RootDir
	}
	common, err := worktreeCommonDirectory(ctx, repo)
	if err != nil {
		return result, err
	}
	expected := ""
	if delivery {
		expected = id.RepositoryCommonDir
	} else {
		expected = record.CommonDir
	}
	commonError := "managed workspace repository identity mismatch"
	if delivery {
		commonError = "managed result repository common directory mismatch"
	}
	if common != expected {
		return result, errors.New(commonError)
	}
	unlock, err := lockWorktreeCommonDirectory(ctx, common)
	if err != nil {
		return result, err
	}
	defer unlock()
	if delivery {
		record, err = readWorktreeRecord(filepath.Join(filepath.Dir(ws.RootDir), worktreeRecordFileName))
		if err != nil {
			return result, fmt.Errorf("read managed result record: %w", err)
		}
		recordedLease, bound := record.LeaseReference()
		if !bound || recordedLease != lease || record.WorkspaceID != ws.ID || record.TaskID != ws.TaskID || record.RunID != ws.RunID || record.RootDir != ws.RootDir || record.CommonDir != common || record.PrivateStore != id.privateStore || record.ExecutionID != id.executionID || record.StoreID != id.storeID || record.BaseCommit != id.BaseCommit || "refs/heads/"+record.Branch != id.Branch || record.State != worktreeRecordReady {
			return result, errors.New("managed result record does not match ready acquisition")
		}
		if WorktreeRecordActivityStale(ws.RootDir) {
			return result, errManagedResultActivityStale
		}
		if _, err := os.Lstat(filepath.Join(filepath.Dir(ws.RootDir), worktreeQuarantineFileName)); !os.IsNotExist(err) {
			return result, errors.New("managed result record is quarantined or inaccessible")
		}
		if !validResultObjectID(id.BaseCommit) || !strings.HasPrefix(id.Branch, "refs/heads/weft/lease/") {
			return result, errors.New("invalid managed result reference")
		}
	}
	if err := record.verifyPrivateDirs(); err != nil {
		return result, err
	}
	branch := "refs/heads/" + record.Branch
	checkout, err := inspectManagedCheckout(ctx, ws.RootDir, record.executionDir(), branch, record.BaseCommit, delivery, managedGitRead)
	if err != nil {
		return result, err
	}
	registered, err := worktreeRegistered(ctx, record.executionDir(), ws.RootDir)
	if err != nil {
		return result, err
	}
	if !registered {
		if delivery {
			return result, errors.New("managed result worktree registration missing")
		}
		return result, errors.New("managed workspace Git registration missing")
	}
	if !delivery {
		if checkout.branch != branch {
			return result, errors.New("managed workspace branch does not match allocation")
		}
		return result, nil
	}
	result.Result = &WorkspaceResultRef{RepositoryCommonDir: common, Branch: id.Branch, BaseCommit: id.BaseCommit, HeadCommit: checkout.head}
	if profile == inspectResultReference {
		return result, validateResultRef(ctx, result.Result)
	}
	status, err := managedGitRead(ctx, ws.RootDir, "status", "--porcelain", "--untracked-files=all")
	if err != nil {
		return result, err
	}
	if err := validateResultRef(ctx, result.Result); err != nil {
		return result, err
	}
	if profile == inspectResultForUse {
		if err := refuseUncommittedSnapshot(ctx, *result.Result); err != nil {
			return result, err
		}
	}
	result.Dirty = status != ""
	if profile == inspectInvocation {
		result.Git, err = inspectManagedInvocationGit(ctx, ws, record, common)
	}
	return result, err
}

type managedCheckout struct {
	head, branch string
}

// inspectManagedCheckout reads the checkout while its caller holds the common
// directory lock. Discard supplies its confined Git reader for the same check.
func inspectManagedCheckout(ctx context.Context, root, common, branch, base string, delivery bool, read func(context.Context, string, ...string) (string, error)) (managedCheckout, error) {
	var result managedCheckout
	args := []string{"rev-parse", "--path-format=absolute", "--git-common-dir", "--show-toplevel", "HEAD^{commit}"}
	want := 4
	if delivery {
		args = append(args, base+"^{commit}", branch+"^{commit}")
		want = 6
	}
	args = append(args, "--symbolic-full-name", "HEAD")
	checkout, err := read(ctx, root, args...)
	if err != nil {
		if delivery {
			return result, fmt.Errorf("managed result checkout/base/head/branch is unreadable: %w", err)
		}
		return result, fmt.Errorf("managed workspace checkout/HEAD: %w", err)
	}
	parts := strings.Split(checkout, "\n")
	if len(parts) != want {
		if delivery {
			return result, errors.New("managed result checkout snapshot incomplete")
		}
		return result, errors.New("managed workspace checkout snapshot incomplete")
	}
	actualCommon, err := filepath.EvalSymlinks(parts[0])
	if err != nil || actualCommon != common {
		if delivery {
			return result, errors.New("managed result repository common directory mismatch")
		}
		return result, errors.New("managed workspace repository identity mismatch")
	}
	top, err := canonicalWorktreePath(parts[1])
	if err != nil || top != filepath.ToSlash(root) {
		if delivery {
			return result, errors.New("managed result checkout top-level mismatch")
		}
		return result, errors.New("managed workspace is not its Git checkout top-level")
	}
	head, symbolic := parts[2], parts[want-1]
	if delivery {
		if symbolic != branch {
			return result, errors.New("managed result HEAD is detached or branch changed")
		}
		if parts[3] != base || !validResultObjectID(head) || parts[4] != head {
			return result, errors.New("managed result base/head/branch commit mismatch")
		}
	} else if !validResultObjectID(head) {
		return result, errors.New("managed workspace HEAD is not a complete commit object id")
	}
	return managedCheckout{head: head, branch: symbolic}, nil
}

// Resolve both administration paths together for linked checkouts and bare stores.
func inspectCheckoutGitDirectories(ctx context.Context, root string, read func(context.Context, string, ...string) (string, error)) (gitDir, common string, err error) {
	output, err := read(ctx, root, "rev-parse", "--path-format=absolute", "--absolute-git-dir", "--git-common-dir")
	if err != nil {
		return "", "", err
	}
	gitDir, common, ok := strings.Cut(output, "\n")
	if !ok || !filepath.IsAbs(gitDir) || !filepath.IsAbs(common) || strings.Contains(common, "\n") {
		return "", "", errors.New("git did not identify the worktree administration directories")
	}
	return gitDir, common, nil
}

func inspectManagedInvocationGit(ctx context.Context, ws *Workspace, record *WorktreeRecord, common string) (*ManagedWorkspaceGit, error) {
	if record.Branch != "weft/lease/"+ws.ID {
		return nil, errors.New("managed invocation branch is not the allocated reference")
	}
	sourceCommon, err := worktreeCommonDirectory(ctx, ws.RepoURL)
	if err != nil {
		return nil, err
	}
	if sourceCommon != common {
		return nil, errors.New("managed invocation source repository mismatch")
	}
	source, err := managedGitRead(ctx, ws.RepoURL, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	source, err = canonicalWorktreePath(source)
	if err != nil || source != record.SourceRoot {
		return nil, errors.New("managed invocation source working tree mismatch")
	}
	common = record.executionDir()
	storage, err := managedGitRead(ctx, ws.RootDir, "config", "--default", "files", "--get", "extensions.refStorage")
	if err != nil {
		return nil, err
	}
	if storage != "files" {
		return nil, errors.New("managed invocation requires files reference storage")
	}
	gitDir, checkoutCommon, err := inspectCheckoutGitDirectories(ctx, ws.RootDir, managedGitRead)
	if err != nil {
		return nil, err
	}
	if physical, err := filepath.EvalSymlinks(checkoutCommon); err != nil || physical != common {
		return nil, errors.Join(errors.New("managed invocation checkout repository mismatch"), err)
	}
	physical, err := filepath.EvalSymlinks(gitDir)
	if err != nil {
		return nil, err
	}
	if physical != gitDir || filepath.Dir(gitDir) != filepath.Join(common, "worktrees") {
		return nil, errors.New("managed invocation Git directory is not a private registration")
	}
	stat, err := os.Lstat(gitDir)
	if err != nil {
		return nil, err
	}
	if !stat.IsDir() || stat.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("managed invocation Git directory is not a real directory")
	}
	backlink := filepath.Join(gitDir, "gitdir")
	stat, err = os.Lstat(backlink)
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() {
		return nil, errors.New("managed invocation Git backlink is not a regular file")
	}
	data, err := os.ReadFile(backlink)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(data)) != filepath.Join(ws.RootDir, ".git") {
		return nil, errors.New("managed invocation Git backlink mismatch")
	}
	objects, err := managedGitRead(ctx, ws.RootDir, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return nil, err
	}
	if objects != filepath.Join(common, "objects") {
		return nil, errors.New("managed invocation object directory differs from common repository")
	}
	return &ManagedWorkspaceGit{PrivateStore: record.PrivateStore, SourceCommonDir: sourceCommon, RootDir: ws.RootDir, SourceRoot: filepath.FromSlash(source), CommonDir: common, GitDir: gitDir, Branch: ws.ManagedIdentity.Branch}, nil
}
