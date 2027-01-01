package executor

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"wefthq.dev/weft/core/gitcompat"
)

// ManagedWorktreeConfig enables durable, independently named workspaces.
// BaseDir must be absolute and outside the source checkout and Git common dir.
type ManagedWorktreeConfig struct {
	// PrivateStore isolates execution from the source repository configuration.
	PrivateStore bool
	// PrivateCommitName and PrivateCommitEmail set the host-selected identity
	// in the execution clone only. Leave both empty to omit local attribution.
	PrivateCommitName, PrivateCommitEmail string
	// StartCommit pins a complete commit object in the source repository.
	StartCommit string
	// StartResult is the immutable retained branch/head certificate for a successor.
	StartResult        *WorkspaceResultRef
	ExpectedSourceHead string
	BaseDir            string
	// SourceRoot pins a caller-selected checkout instead of ProvisionOpts.RepoURL.
	// Empty preserves explicit per-acquisition source selection.
	SourceRoot string
	// Lease binds one acquisition to its acknowledged admission activity. A nil
	// Lease is a scoping factory and historical cleanup configuration only.
	Lease *ManagedWorktreeLease
}

// ManagedWorktreeBase reports the provisioner's canonical runtime locator.
func (p *managedWorktreeProvisioner) ManagedWorktreeBase() string { return p.baseDir }

// ManagedWorktreeLease supplies opaque identity and provider-clock activity.
// Neither field of Ref is parsed, and this evidence grants no execution authority.
type ManagedWorktreeLease struct {
	Ref               LeaseRef
	HeartbeatInterval time.Duration
	ServerTime        time.Time
}

// WorkspaceRenewalRecorder durably advances activity for a matching acquisition.
// Stop observation before Cleanup; an update never recreates a removed record.
type WorkspaceRenewalRecorder interface {
	RecordWorkspaceRenewal(context.Context, *Workspace, LeaseRef, time.Time) error
}

type managedWorktreeProvisioner struct {
	privateStore       bool
	privateCommitName  string
	privateCommitEmail string
	mu                 sync.Mutex
	fleet              *fleetGitManagedSource
	lease              *ManagedWorktreeLease
	baseDir            string
	sourceRoot         string
	startCommit        string
	startResult        *WorkspaceResultRef
	expectedSourceHead string
	writeRecord        func(string, WorktreeRecord) error
	syncGroup          func(string) error
}

func (p *managedWorktreeProvisioner) persistRecord(path string, record WorktreeRecord) error {
	if p.writeRecord != nil {
		return p.writeRecord(path, record)
	}
	return writeWorktreeRecord(path, record)
}

func (p *managedWorktreeProvisioner) syncGroupDirectory(path string) error {
	if p.syncGroup != nil {
		return p.syncGroup(path)
	}
	return syncWorktreeDirectory(path)
}

// NewManagedWorktreeProvisioner is opt-in: legacy ModeWorktree remains unchanged.
// Each Provision creates its own branch; a nonempty ProvisionOpts.Branch is
// rejected. Until the allocating record is durable, errors return nil and a
// failed initial record write removes its empty allocation. A Workspace, even
// on error, is returned only after conservative publication is durable. Failed
// publication returns nil; its unpublished allocation remains discoverable for
// checked cleanup. A nil Lease configuration cannot
// acquire a workspace; ScopeManagedLease binds it to existing admission evidence.
func NewManagedWorktreeProvisioner(config ManagedWorktreeConfig) (Provisioner, error) {
	if (config.PrivateCommitName == "") != (config.PrivateCommitEmail == "") {
		return nil, errors.New("incomplete private Git commit identity")
	}
	if config.ExpectedSourceHead != "" && (config.StartResult == nil || !validResultObjectID(config.ExpectedSourceHead)) {
		return nil, ErrStartChanged
	}
	if config.StartCommit != "" && !validResultObjectID(config.StartCommit) {
		return nil, errors.New("managed start must be a complete commit object ID")
	}
	if !filepath.IsAbs(config.BaseDir) {
		return nil, errors.New("managed worktree base must be absolute")
	}
	base, err := canonicalWorktreePath(config.BaseDir)
	if err != nil {
		return nil, err
	}
	var source string
	if config.SourceRoot != "" {
		if !filepath.IsAbs(config.SourceRoot) {
			return nil, errors.New("managed source checkout must be absolute")
		}
		canonical, err := canonicalWorktreePath(config.SourceRoot)
		if err != nil {
			return nil, err
		}
		source = filepath.FromSlash(canonical)
	}
	var lease *ManagedWorktreeLease
	if config.Lease != nil {
		copy := *config.Lease
		if copy.Ref.Token == "" || copy.Ref.Generation == "" || copy.HeartbeatInterval <= 0 || copy.ServerTime.IsZero() {
			return nil, errors.New("managed lease requires complete identity, heartbeat interval and admission server time")
		}
		lease = &copy
	}
	var startResult *WorkspaceResultRef
	if config.StartResult != nil {
		copy := *config.StartResult
		startResult = &copy
		if config.StartCommit != copy.HeadCommit {
			return nil, errors.New("managed start differs from certified head")
		}
	}
	return &managedWorktreeProvisioner{privateStore: config.PrivateStore, privateCommitName: config.PrivateCommitName, privateCommitEmail: config.PrivateCommitEmail, baseDir: filepath.FromSlash(base), sourceRoot: source, startCommit: config.StartCommit, startResult: startResult, expectedSourceHead: config.ExpectedSourceHead, lease: lease}, nil
}

func (*managedWorktreeProvisioner) VerifiesTeardown() {}

var _ TeardownVerifier = (*managedWorktreeProvisioner)(nil)

func managedGitRead(ctx context.Context, repo string, args ...string) (string, error) {
	if ctx.Value(privateGitKey{}) != nil {
		value, err := privateGit(ctx, repo, args...)
		return strings.TrimSpace(value), err
	}
	if adapter, _ := ctx.Value(fleetWorktreeGitKey{}).(*FleetGitAdapter); adapter != nil {
		return adapter.read(ctx, repo, args...)
	}
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", repo}, args...)...)
	if err := gitcompat.CheckCommand(ctx, cmd); err != nil {
		return "", err
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return "", fmt.Errorf("git %s: %w\n%s%s", args[0], err, out, stderr.Bytes())
	}
	return strings.TrimSpace(string(out)), nil
}

func privateWorktreeDirectory(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	stat, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !stat.IsDir() || stat.Mode().Perm() != 0700 {
		return fmt.Errorf("managed directory %q must be a real owner-only directory", path)
	}
	return syncWorktreeDirectory(filepath.Dir(path))
}

func pathInsideWorktree(parent, path string) bool {
	rel, err := filepath.Rel(parent, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func (p *managedWorktreeProvisioner) Provision(ctx context.Context, opts ProvisionOpts) (workspace *Workspace, provisionErr error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.lease == nil {
		return nil, errors.New("managed workspace acquisition requires an admitted lease binding")
	}
	if p.sourceRoot != "" {
		opts.RepoURL = p.sourceRoot
	}
	if strings.TrimSpace(opts.RunID) == "" {
		return nil, errors.New("bound managed worktree requires a run ID")
	}
	if opts.Lease != p.lease.Ref {
		return nil, errors.New("managed worktree requires the captured matching lease reference")
	}
	if err := validateTaskID(opts.TaskID); err != nil {
		return nil, err
	}
	if opts.Branch != "" && p.fleet != nil {
		return nil, errors.New("managed worktrees choose their own branch")
	}
	var fleetBase string
	var publication *fleetGitPublication
	if p.fleet != nil {
		var err error
		if publication, err = p.fleet.admit(opts, p.lease.Ref); err != nil {
			return nil, err
		}
		fetched, err := p.fleet.adapter.FetchBase(ctx, publication.run, publication.descriptor)
		if err != nil {
			return nil, err
		}
		ctx = p.fleet.gitContext(ctx)
		opts.RepoURL, fleetBase = fetched.Repository, fetched.BaseOID
	}
	if opts.RepoURL == "" {
		return nil, errors.New("managed worktree requires a source repository")
	}
	if err := validateGitArg("RepoURL", opts.RepoURL); err != nil {
		return nil, err
	}
	if opts.Branch != "" {
		return nil, errors.New("managed worktrees choose their own branch")
	}
	if p.privateStore {
		ctx = context.WithValue(ctx, privateGitKey{}, true)
	}
	common, err := p.commonDirectory(ctx, opts.RepoURL)
	if err != nil {
		return nil, err
	}
	if p.fleet != nil && common != filepath.Join(opts.RepoURL, ".git") {
		return nil, errors.New("fleet worktree cache Git directory changed after fetch")
	}
	source, err := managedGitRead(ctx, opts.RepoURL, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	source, err = canonicalWorktreePath(source)
	if err != nil {
		return nil, err
	}
	if err := ValidateManagedWorktreeLocation(source, common, p.baseDir); err != nil {
		return nil, err
	}
	// Pin one commit before allocation; Git add receives that object ID explicitly.
	base := fleetBase
	switch {
	case p.fleet != nil:
		// FetchBase verified the exact base from a fresh source-ref fetch.
	case p.startCommit == "" && p.startResult == nil:
		base, err = ResolveManagedSourceHead(ctx, opts.RepoURL)
	default:
		base, err = p.resolveStartCommit(ctx, opts.RepoURL)
	}
	if err != nil {
		return nil, err
	}
	id, err := generateID()
	if err != nil {
		return nil, err
	}
	group := filepath.Join(p.baseDir, fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(common)))))
	if err := privateWorktreeDirectory(p.baseDir); err != nil {
		return nil, err
	}
	if err := privateWorktreeDirectory(group); err != nil {
		return nil, err
	}
	dir := filepath.Join(group, id)
	if err := os.Mkdir(dir, 0700); err != nil {
		return nil, fmt.Errorf("create managed workspace directory: %w", err)
	}
	if err := p.syncGroupDirectory(group); err != nil {
		return nil, errors.Join(err, os.Remove(dir), p.syncGroupDirectory(group))
	}
	root := filepath.Join(dir, "tree")
	ws := &Workspace{RunID: opts.RunID, ID: id, Mode: ModeWorktree, RootDir: root, TaskID: opts.TaskID, RepoURL: opts.RepoURL}
	record := WorktreeRecord{PrivateStore: p.privateStore, ExternalEffect: &ExternalEffectRecord{Scope: ExternalEffectScope, Status: "unstarted"}, RunID: opts.RunID, Version: WorktreeRecordVersion, WorkspaceID: id, RootDir: root, CommonDir: common, BaseCommit: base, Branch: "weft/lease/" + id, CreatedAt: time.Now().UTC(), State: worktreeRecordAllocating,
		LeaseToken: p.lease.Ref.Token, LeaseGeneration: p.lease.Ref.Generation,
		TaskID: opts.TaskID, SourceRoot: filepath.ToSlash(source),
		HeartbeatInterval: p.lease.HeartbeatInterval, LastRenewalServerTime: p.lease.ServerTime,
		RecoveryDisposition: WorktreeUnpublished}
	recordPath := filepath.Join(dir, worktreeRecordFileName)
	if err := p.persistRecord(recordPath, record); err != nil {
		// No Git add has run yet, so only our record and writer temporaries exist.
		files, cleanupErr := filepath.Glob(filepath.Join(dir, ".record-*"))
		for _, path := range append(files, recordPath) {
			if removeErr := os.Remove(path); removeErr != nil && !os.IsNotExist(removeErr) {
				cleanupErr = errors.Join(cleanupErr, removeErr)
			}
		}
		cleanupErr = errors.Join(cleanupErr, os.Remove(dir), syncWorktreeDirectory(group))
		return nil, errors.Join(fmt.Errorf("write allocating workspace record: %w", err), cleanupErr)
	}
	// A partial workspace is also publication: a runner may immediately report
	// its error. Persist conservative retention before returning any workspace.
	defer func() {
		if workspace != nil && provisionErr != nil {
			record.RecoveryDisposition = WorktreeRecoveryUnsettled
			if err := p.persistRecord(recordPath, record); err != nil {
				workspace = nil
				provisionErr = errors.Join(provisionErr, fmt.Errorf("publish partial workspace record: %w", err))
			}
		}
	}()
	unlock, err := p.lockRepository(ctx, opts.RepoURL, common)
	if err != nil {
		return ws, err
	}
	if p.expectedSourceHead != "" {
		if _, err = ValidateUnmergedStart(ctx, opts.RepoURL, *p.startResult, p.expectedSourceHead); err != nil {
			unlock()
			return ws, err
		}
	}
	args := []string{"worktree", "add", "-b", record.Branch, "--", root, base}
	var addErr error
	if p.privateStore {
		if addErr = p.allocatePrivate(&record, recordPath); addErr == nil {
			addErr = record.createPrivate(ctx, p.privateCommitName, p.privateCommitEmail)
		}
	} else if p.fleet != nil {
		_, addErr = p.fleet.adapter.read(ctx, opts.RepoURL, args...)
	} else {
		var out []byte
		cmd := exec.CommandContext(ctx, "git", append([]string{"-C", opts.RepoURL}, args...)...)
		if p.expectedSourceHead != "" {
			cmd.Env = append(cmd.Environ(), "GIT_NO_LAZY_FETCH=1")
		}
		out, addErr = cmd.CombinedOutput()
		if addErr != nil {
			if ctx.Err() != nil {
				addErr = ctx.Err()
			}
			addErr = fmt.Errorf("git worktree add: %w\n%s", addErr, out)
		}
	}
	unlock()
	if addErr != nil {
		return ws, addErr
	}
	if err := os.Chmod(root, 0700); err != nil {
		return ws, err
	}
	record.State = worktreeRecordReady
	record.RecoveryDisposition = WorktreeRecoveryUnsettled
	if err := p.persistRecord(recordPath, record); err != nil {
		return nil, fmt.Errorf("publish ready workspace record: %w", err)
	}
	if err := p.validateReadiness(ctx, ws, opts.Lease, common, "refs/heads/"+record.Branch, base); err != nil {
		return ws, fmt.Errorf("validate managed workspace publication: %w", err)
	}
	ws.ManagedIdentity = &ManagedWorkspaceIdentity{privateStore: p.privateStore, storeID: record.StoreID, executionID: record.ExecutionID, RunID: opts.RunID, WorkspaceID: id, RootDir: root, RepositoryCommonDir: common, Branch: "refs/heads/" + record.Branch, BaseCommit: base, Lease: p.lease.Ref, localLeaseBranch: p.fleet == nil, fleet: publication}
	return ws, nil
}

func (p *managedWorktreeProvisioner) Cleanup(ctx context.Context, ws *Workspace) error {
	if branch, ok := ctx.Value(failedLeaseBranchKey{}).(*failedLeaseBranch); ok && p.fleet == nil {
		return p.disposeFailedLeaseBranch(ctx, ws, branch, WorktreeCleanupReady)
	}
	if p.fleet != nil && isFleetWorkspace(ws) && ctx.Value(fleetCleanupKey{}) != nil {
		record, err := readWorktreeRecord(fleetRecordPath(ws))
		if err != nil {
			return err
		}
		ctx = p.fleet.gitContext(ctx)
		if err := RemoveManagedWorktreeTree(ctx, p.baseDir, *record, ws.ManagedIdentity.result); err != nil {
			return err
		}
		return FinalizeManagedWorktree(ctx, p.baseDir, *record)
	}
	return p.cleanup(ctx, ws, false, nil, nil, nil)
}

func (p *managedWorktreeProvisioner) cleanup(ctx context.Context, ws *Workspace, treeOnly bool, expected *WorktreeRecord, evidence *WorkspaceDiscardEvidence, emptyAttempt *uint64) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if ws == nil || ws.RootDir == "" {
		return nil
	}
	if ws.RepoURL == "" {
		return errors.New("worktree cleanup requires the original repository path")
	}
	if err := validateGitArg("RepoURL", ws.RepoURL); err != nil {
		return err
	}
	if !validManagedWorkspaceID(ws.ID) {
		return errors.New("invalid managed workspace ID")
	}
	if p.fleet != nil {
		ctx = p.fleet.gitContext(ctx)
	}
	if p.privateStore || (expected != nil && expected.PrivateStore) {
		ctx = context.WithValue(ctx, privateGitKey{}, true)
	}
	common, err := p.commonDirectory(ctx, ws.RepoURL)
	if err != nil {
		return err
	}
	group := filepath.Join(p.baseDir, fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(common)))))
	dir := filepath.Join(group, ws.ID)
	if ws.RootDir != filepath.Join(dir, "tree") {
		return errors.New("workspace is outside the configured managed location")
	}
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		if expected != nil {
			return errors.New("workspace record disappeared before removal")
		}
		if p.fleet != nil {
			unlock, err := p.lockRepository(ctx, ws.RepoURL, common)
			if err != nil {
				return err
			}
			defer unlock()
			return p.removeWorktreeLocked(ctx, ws, true)
		}
		return (&worktreeProvisioner{}).Cleanup(ctx, ws)
	} else if err != nil {
		return err
	}
	canonicalDir, err := canonicalWorktreePath(dir)
	if err != nil {
		return err
	}
	if filepath.FromSlash(canonicalDir) != dir {
		return errors.New("managed workspace directory changed its canonical location")
	}
	marker := filepath.Join(dir, worktreeQuarantineFileName)
	if _, err := os.Lstat(marker); err == nil {
		return fmt.Errorf("managed workspace quarantined at %q; retaining it", marker)
	} else if !os.IsNotExist(err) {
		return err
	}
	recordPath := filepath.Join(dir, worktreeRecordFileName)
	record, err := readWorktreeRecord(recordPath)
	if err != nil {
		return quarantineWorktreeRecord(dir, err)
	}
	if record.WorkspaceID != ws.ID || record.RootDir != ws.RootDir || record.CommonDir != common || (record.Version >= 2 && record.TaskID != ws.TaskID) || (record.Version >= 3 && record.RunID != ws.RunID) {
		return quarantineWorktreeRecord(dir, errors.New("workspace record does not match managed identity"))
	}
	if stat, err := os.Lstat(ws.RootDir); err == nil && stat.Mode()&os.ModeSymlink != 0 {
		return quarantineWorktreeRecord(dir, errors.New("managed root became a symlink"))
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	unlock, err := p.lockRepository(ctx, ws.RepoURL, common)
	if err != nil {
		return err
	}
	err = func() error {
		defer unlock()
		unlockRecord, err := lockWorktreeRecordDirectory(ctx, common, ws.ID)
		if err != nil {
			return err
		}
		defer unlockRecord()
		fresh, err := readWorktreeRecord(recordPath)
		if err != nil {
			return err
		}
		if record.PrivateStore != fresh.PrivateStore || record.ExecutionID != fresh.ExecutionID || record.StoreID != fresh.StoreID {
			return errors.New("private workspace changed during cleanup")
		}
		record = fresh
		if expected == nil && record.LeaseBranchRetentionReason != "" {
			return errors.New("workspace has a retained lease branch disposition")
		}
		if !fleetCleanupAllowed(ctx, record) {
			return errors.New("fleet workspace lacks cleanup authorization")
		}
		if expected != nil {
			if WorktreeRecordActivityStale(ws.RootDir) {
				return errors.New("active-unknown: workspace activity record became stale")
			}
			if !record.Equal(expected) {
				return errors.New("workspace record changed before tree removal")
			}
		}
		if err := checkEffectManifest(record); err != nil {
			return err
		}
		if record.ExternalEffectHeld() || (record.EntryClosed && expected == nil) {
			return errors.New("external effect inspection hold; retaining workspace")
		}
		if record.PrivateStore {
			if record.State == worktreeRecordAllocating {
				if _, err := os.Lstat(ws.RootDir); os.IsNotExist(err) {
					return nil
				}
			}
			if err := record.verifyPrivateDirs(); err != nil {
				return err
			}
			if record.State == worktreeRecordReady {
				branch := "refs/heads/" + record.Branch
				tip, err := privateGit(ctx, record.executionDir(), "rev-parse", "--verify", branch+"^{commit}")
				if err != nil {
					return err
				}
				if err := verifyPrivateSourceRef(ctx, common, branch, tip); err != nil {
					return err
				}
			}
			wsCopy := *ws
			wsCopy.RepoURL = record.executionDir()
			ws = &wsCopy
		}
		if record.State == worktreeRecordAllocating {
			registered, err := p.worktreeRegistered(ctx, ws.RepoURL, ws.RootDir)
			if err != nil {
				return err
			}
			if !registered {
				if err := os.Remove(ws.RootDir); err != nil && !os.IsNotExist(err) {
					return fmt.Errorf("remove empty allocation directory: %w", err)
				}
			}
		}
		if ws.ManagedIdentity != nil && ws.ManagedIdentity.result != nil {
			if err := ValidateWorkspaceResultRef(ctx, ws.ManagedIdentity.result); err != nil {
				return err
			}
		}
		if evidence != nil {
			if err := verifyWorkspaceDiscardEvidence(ctx, *record, *ws.ManagedIdentity.result, *evidence); err != nil {
				return err
			}
		}
		if emptyAttempt != nil {
			if err := checkEmptyDiscardLocked(ctx, *record, *ws.ManagedIdentity.result, *emptyAttempt); err != nil {
				return err
			}
			return p.removeWorktreeLocked(ctx, ws, false)
		}
		if record.PreEntryDiscardVerified() {
			return p.cleanupVerifiedPreEntryLocked(ctx, ws, record)
		}
		return p.removeWorktreeLocked(ctx, ws, true)
	}()
	if err != nil {
		return err
	}
	if treeOnly {
		return nil
	}
	return finalizeManagedRecord(dir, group, recordPath, record)
}

// Keep operator work if the branch moved or the worktree gained changes.
// The caller holds both the repository and record locks.
func (p *managedWorktreeProvisioner) cleanupVerifiedPreEntryLocked(ctx context.Context, ws *Workspace, record *WorktreeRecord) error {
	branch := "refs/heads/" + record.Branch
	ref, err := managedGitRead(ctx, ws.RepoURL, "for-each-ref", "--format=%(refname) %(objectname) %(symref)", "--", branch)
	if err != nil {
		return err
	}
	if ref != "" && ref != branch+" "+record.BaseCommit {
		return errors.New("verified pre-entry branch changed")
	}
	if _, err := os.Lstat(ws.RootDir); err == nil {
		head, err := managedGitRead(ctx, ws.RootDir, "symbolic-ref", "HEAD")
		if err != nil {
			return err
		}
		if ref == "" || head != branch {
			return errors.New("verified pre-entry checkout changed")
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := p.removeWorktreeLocked(ctx, ws, false); err != nil || ref == "" {
		return err
	}
	listing, err := managedGitRead(ctx, ws.RepoURL, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return err
	}
	if strings.Contains("\x00"+listing, "\x00branch "+branch+"\x00") {
		return errors.New("verified pre-entry branch is checked out in another worktree")
	}
	if record.PrivateStore {
		if err := verifyPrivateSourceRef(ctx, record.CommonDir, branch, record.BaseCommit); err != nil {
			return err
		}
		_, err = privateGit(ctx, record.CommonDir, "update-ref", "--no-deref", "-d", branch, record.BaseCommit)
		return err
	}
	_, err = managedGitRead(ctx, ws.RepoURL, "update-ref", "--no-deref", "-d", branch, record.BaseCommit)
	return err
}

func finalizeManagedRecord(dir, group, recordPath string, record *WorktreeRecord) error {
	if err := checkEffectManifest(record); err != nil {
		return err
	}
	if record.PrivateStore {
		if err := record.removePrivateRepos(dir); err != nil {
			return err
		}
	}
	if err := clearEffectManifests(record); err != nil {
		return err
	}
	if err := clearWorktreeActivityStale(record.RootDir); err != nil {
		return err
	}
	if err := os.Remove(recordPath); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := syncWorktreeDirectory(dir); err != nil {
		return err
	}
	if err := os.Remove(dir); err != nil {
		// Preserve known identity for retry when a nonempty directory cannot be removed.
		return errors.Join(err, writeWorktreeRecord(recordPath, *record))
	}
	return syncWorktreeDirectory(group)
}

// RecordWorkspaceRenewal serializes with this acquisition's provisioning and
// teardown. It refuses mismatched/regressing evidence and quarantined records.
func (p *managedWorktreeProvisioner) RecordWorkspaceRenewal(ctx context.Context, ws *Workspace, ref LeaseRef, serverTime time.Time) (renewalErr error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	defer func() {
		if renewalErr != nil && ws != nil && validManagedWorkspaceID(ws.ID) && pathInsideWorktree(p.baseDir, filepath.Dir(ws.RootDir)) {
			renewalErr = &workspaceRenewalRecordError{ws.RootDir, errors.Join(renewalErr, markWorktreeActivityStale(ws.RootDir, renewalErr))}
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	if ws == nil || !validManagedWorkspaceID(ws.ID) || p.lease == nil || ref != p.lease.Ref {
		return errors.New("workspace renewal requires its matching managed lease")
	}
	dir := filepath.Dir(ws.RootDir)
	canonical, err := canonicalWorktreePath(dir)
	if err != nil {
		return err
	}
	if filepath.FromSlash(canonical) != dir || filepath.Base(dir) != ws.ID || filepath.Base(ws.RootDir) != "tree" || !pathInsideWorktree(p.baseDir, dir) {
		return errors.New("workspace renewal is outside the managed location")
	}
	if _, err := os.Lstat(filepath.Join(dir, worktreeQuarantineFileName)); err == nil {
		return errors.New("workspace renewal refuses quarantined record")
	} else if !os.IsNotExist(err) {
		return err
	}
	unlockRecord, lockErr := p.lockWorkspaceRecord(ctx, ws)
	if lockErr != nil {
		return lockErr
	}
	defer unlockRecord()
	path := filepath.Join(dir, worktreeRecordFileName)
	record, err := readWorktreeRecord(path)
	if err != nil {
		return err
	}
	got, ok := record.LeaseReference()
	if !ok || got != ref || record.WorkspaceID != ws.ID || record.RootDir != ws.RootDir || record.TaskID != ws.TaskID || record.RunID != ws.RunID {
		return errors.New("workspace renewal record does not match acquisition")
	}
	if serverTime.IsZero() || serverTime.Before(record.LastRenewalServerTime) {
		return errors.New("workspace renewal activity is missing or regressing")
	}
	record.LastRenewalServerTime = serverTime
	if err := p.persistRecord(path, *record); err != nil {
		return err
	}
	return clearWorktreeActivityStale(ws.RootDir)
}

var _ WorkspaceRenewalRecorder = (*managedWorktreeProvisioner)(nil)

func (p *managedWorktreeProvisioner) ScopeManagedLease(ref LeaseRef, heartbeat time.Duration, anchor time.Time) (LeaseWorkspaceProvisioner, error) {
	scoped, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{PrivateStore: p.privateStore, PrivateCommitName: p.privateCommitName, PrivateCommitEmail: p.privateCommitEmail, BaseDir: p.baseDir, SourceRoot: p.sourceRoot, StartCommit: p.startCommit, StartResult: p.startResult, ExpectedSourceHead: p.expectedSourceHead, Lease: &ManagedWorktreeLease{Ref: ref, HeartbeatInterval: heartbeat, ServerTime: anchor}})
	if err != nil {
		return nil, err
	}
	provider := scoped.(*managedWorktreeProvisioner)
	provider.fleet = p.fleet
	return provider, nil
}

func (p *managedWorktreeProvisioner) RecordWorkspaceDisposition(ctx context.Context, ws *Workspace, value string) error {
	if branch, ok := ctx.Value(failedLeaseBranchKey{}).(*failedLeaseBranch); ok && p.fleet == nil && value != WorktreeCleanupReady {
		return p.disposeFailedLeaseBranch(ctx, ws, branch, value)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if p.lease == nil {
		return errors.New("workspace disposition requires a managed lease binding")
	}
	// Only initial allocation writes may create unpublished evidence. Every
	// checked disposition update is conservative publication or release evidence.
	if value != WorktreeRecoveryUnsettled && value != WorktreeInspectionOnly && value != WorktreeCleanupReady {
		return errors.New("unsupported workspace recovery disposition")
	}
	if ws == nil || !validManagedWorkspaceID(ws.ID) {
		return errors.New("invalid managed workspace disposition identity")
	}
	dir := filepath.Dir(ws.RootDir)
	canonical, err := canonicalWorktreePath(dir)
	if err != nil {
		return err
	}
	if filepath.FromSlash(canonical) != dir || filepath.Base(dir) != ws.ID || !pathInsideWorktree(p.baseDir, dir) {
		return errors.New("workspace disposition is outside managed location")
	}
	if _, err := os.Lstat(filepath.Join(dir, worktreeQuarantineFileName)); err == nil {
		return errors.New("workspace disposition refuses quarantine")
	} else if !os.IsNotExist(err) {
		return err
	}
	unlockRecord, lockErr := p.lockWorkspaceRecord(ctx, ws)
	if lockErr != nil {
		return lockErr
	}
	defer unlockRecord()
	path := filepath.Join(dir, worktreeRecordFileName)
	record, err := readWorktreeRecord(path)
	if err != nil {
		return err
	}
	ref, ok := record.LeaseReference()
	group := filepath.Join(p.baseDir, fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(record.CommonDir)))))
	if !ok || ref != p.lease.Ref || record.WorkspaceID != ws.ID || record.RootDir != ws.RootDir || record.TaskID != ws.TaskID || record.RunID != ws.RunID || ws.RootDir != filepath.Join(group, ws.ID, "tree") {
		return errors.New("workspace disposition record does not match acquisition")
	}
	if value == WorktreeCleanupReady && record.LeaseBranchRetentionReason != "" {
		return errors.New("workspace has a retained lease branch disposition")
	}
	record.RecoveryDisposition = value
	if disposition, ok := ctx.Value(fleetDispositionKey{}).(fleetDisposition); ok && p.fleet != nil {
		record.Version = WorktreeRecordVersion
		record.FleetRetentionReason = disposition.reason
		if record.FleetPublication != nil {
			record.FleetPublication.DrainProven = disposition.drainProven
			record.FleetPublication.TerminalConfirmed = record.FleetPublication.TerminalConfirmed || disposition.terminalConfirmed
		}
	}
	return p.persistRecord(path, *record)
}

var _ LeaseWorkspaceProvisioner = (*managedWorktreeProvisioner)(nil)

func (p *managedWorktreeProvisioner) resolveStartCommit(ctx context.Context, source string) (string, error) {
	if p.startResult != nil {
		if err := ValidateManagedStartResult(ctx, source, p.startResult); err != nil {
			return "", err
		}
	}
	resolved, err := managedGitRead(ctx, source, "rev-parse", "--verify", p.startCommit+"^{commit}")
	if err != nil {
		return "", err
	}
	if resolved != p.startCommit {
		return "", errors.New("managed start does not identify the exact commit")
	}
	return resolved, nil
}

// ValidateManagedStartResult binds a retained result to the selected source's
// common repository and rechecks its branch/head before a fresh allocation.
func ValidateManagedStartResult(ctx context.Context, source string, result *WorkspaceResultRef) error {
	common, err := worktreeCommonDirectory(ctx, source)
	if err != nil {
		return err
	}
	if result == nil || common != result.RepositoryCommonDir {
		return &WorkspaceResultRecoveryError{Err: errors.New("predecessor result belongs to a different repository")}
	}
	if err := refuseUncommittedSnapshot(ctx, *result); err != nil {
		return &WorkspaceResultRecoveryError{Err: err}
	}
	return nil
}
