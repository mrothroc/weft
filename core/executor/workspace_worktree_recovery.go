package executor

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ManagedWorktreeEntry contains validated identity or a diagnostic for retained
// material. An invalid entry never authorizes removal.
type ManagedWorktreeEntry struct {
	Record  *WorktreeRecord
	RootDir string
	Err     error
	// SlotID and Issue describe inventory even when the record cannot be read.
	SlotID string
	Issue  string
}

// CanonicalWorktreePath resolves existing ancestors while retaining a missing
// leaf, permitting checked retries after tree removal.
func CanonicalWorktreePath(path string) (string, error) { return canonicalWorktreePath(path) }

// WorktreeCommonDirectory resolves the repository's canonical metadata scope.
func WorktreeCommonDirectory(ctx context.Context, source string) (string, error) {
	return worktreeCommonDirectory(ctx, source)
}

// DiscoverManagedWorktrees reads only this repository's managed group and the
// exact source attachment. Invalid records are retained and quarantined; v1
// records remain visible but cannot acquire an inferred source or lease.
func DiscoverManagedWorktrees(ctx context.Context, base, source string) ([]ManagedWorktreeEntry, error) {
	return discoverManagedWorktrees(ctx, base, source, true)
}

// InspectManagedWorktrees lists retained material without writing quarantine markers.
func InspectManagedWorktrees(ctx context.Context, base, source string) ([]ManagedWorktreeEntry, error) {
	return discoverManagedWorktrees(ctx, base, source, false)
}

func discoverManagedWorktrees(ctx context.Context, base, source string, quarantine bool) ([]ManagedWorktreeEntry, error) {
	if source == "" || !filepath.IsAbs(source) || !filepath.IsAbs(base) {
		return nil, errors.New("managed discovery requires absolute base and source")
	}
	canonicalSource, err := canonicalWorktreePath(source)
	if err != nil {
		return nil, err
	}
	canonicalBase, err := canonicalWorktreePath(base)
	if err != nil {
		return nil, err
	}
	common, err := worktreeCommonDirectory(ctx, source)
	if err != nil {
		return nil, err
	}
	if err := ValidateManagedWorktreeLocation(filepath.FromSlash(canonicalSource), common, filepath.FromSlash(canonicalBase)); err != nil {
		return nil, fmt.Errorf("managed discovery base is inside repository: %w", err)
	}
	group := filepath.Join(filepath.FromSlash(canonicalBase), fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(common)))))
	slots, err := os.ReadDir(group)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var result []ManagedWorktreeEntry
	for _, slot := range slots {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		dir := filepath.Join(group, slot.Name())
		entry := ManagedWorktreeEntry{RootDir: filepath.Join(dir, "tree")}
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 || info.Mode()&os.ModeSymlink != 0 || !validManagedWorkspaceID(slot.Name()) {
			entry.Err = errors.New("invalid managed workspace directory")
			entry.Issue = "workspace_slot_invalid"
			result = append(result, entry)
			continue
		}
		entry.SlotID = slot.Name()
		if _, err := os.Lstat(filepath.Join(dir, worktreeQuarantineFileName)); err == nil {
			entry.Err = errors.New("workspace quarantined")
			entry.Issue = "record_quarantined"
			result = append(result, entry)
			continue
		} else if !os.IsNotExist(err) {
			entry.Err = err
			entry.Issue = "quarantine_status_unreadable"
			result = append(result, entry)
			continue
		}
		record, err := readWorktreeRecord(filepath.Join(dir, worktreeRecordFileName))
		if err != nil {
			entry.Err = err
			entry.Issue = "record_unreadable"
			if quarantine {
				entry.Err = quarantineWorktreeRecord(dir, err)
			}
			result = append(result, entry)
			continue
		}
		if record.Version >= 2 && record.SourceRoot != canonicalSource {
			continue
		}
		entry.Record = record
		validIdentity := record.WorkspaceID == slot.Name() && record.RootDir == entry.RootDir && record.CommonDir == common
		if (quarantine || validIdentity) && WorktreeRecordActivityStale(entry.RootDir) {
			entry.Err = errors.New("active-unknown: workspace activity record is stale")
			entry.Issue = "workspace_activity_stale"
		} else if !validIdentity {
			entry.Err = errors.New("managed discovery identity mismatch")
			entry.Issue = "record_identity_conflict"
			if quarantine {
				entry.Err = quarantineWorktreeRecord(dir, entry.Err)
			} else {
				entry.Record = nil
			}
		}
		result = append(result, entry)
	}
	return result, nil
}

// RemoveManagedWorktreeTree performs checked, locked Git removal but leaves the
// record durable. The caller must retain its own authorization until it commits.
func RemoveManagedWorktreeTree(ctx context.Context, base string, record WorktreeRecord, result ...*WorkspaceResultRef) error {
	return removeManagedWorktreeTree(ctx, base, record, nil, nil, result...)
}

// RemoveManagedWorktreeTreeWithEvidence verifies the archived bytes and the
// current checkout under the same locks as checked Git removal.
func RemoveManagedWorktreeTreeWithEvidence(ctx context.Context, base string, record WorktreeRecord, result *WorkspaceResultRef, evidence WorkspaceDiscardEvidence) error {
	return removeManagedWorktreeTree(ctx, base, record, &evidence, nil, result)
}

func removeManagedWorktreeTree(ctx context.Context, base string, record WorktreeRecord, evidence *WorkspaceDiscardEvidence, emptyAttempt *uint64, result ...*WorkspaceResultRef) error {
	if _, ok := record.LeaseReference(); !ok {
		return errors.New("tree removal requires recorded acquisition identity")
	}
	p, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{BaseDir: base})
	if err != nil {
		return err
	}
	ws := &Workspace{RunID: record.RunID, ID: record.WorkspaceID, RootDir: record.RootDir, RepoURL: filepath.FromSlash(record.SourceRoot), TaskID: record.TaskID, Mode: ModeWorktree}
	if len(result) != 0 {
		if len(result) != 1 || result[0] == nil || result[0].RepositoryCommonDir != record.CommonDir || result[0].Branch != "refs/heads/"+record.Branch || result[0].BaseCommit != record.BaseCommit {
			return errors.New("removal result reference does not match the managed record")
		}
		ws.ManagedIdentity = &ManagedWorkspaceIdentity{result: result[0]}
	}
	managed := p.(*managedWorktreeProvisioner)
	if adapter, ok := ctx.Value(fleetWorktreeGitKey{}).(*FleetGitAdapter); ok {
		managed.fleet = &fleetGitManagedSource{adapter: adapter}
	}
	return managed.cleanup(ctx, ws, true, &record, evidence, emptyAttempt)
}

// InspectManagedWorktreeDiscard validates the retained Git reference and workspace
// barriers. The caller must hold the acquisition's authority through removal.
func InspectManagedWorktreeDiscard(ctx context.Context, record WorktreeRecord) (*WorkspaceResultRef, error) {
	return inspectManagedWorktreeDiscard(ctx, record, WorktreeInspectionOnly, false)
}

// InspectManagedWorktreeDirtyDiscard admits the conservative disposition for
// a failure already verified by the historical terminal receipt owner.
func InspectManagedWorktreeDirtyDiscard(ctx context.Context, record WorktreeRecord) (*WorkspaceResultRef, error) {
	return inspectManagedWorktreeDiscard(ctx, record, WorktreeInspectionOnly, true)
}

// InspectManagedWorktreeSettledDiscard checks a retained workspace whose caller
// has verified and holds settlement authority through removal.
func InspectManagedWorktreeSettledDiscard(ctx context.Context, record WorktreeRecord) (*WorkspaceResultRef, error) {
	return inspectManagedWorktreeDiscard(ctx, record, WorktreeRecoveryUnsettled, false)
}

func inspectManagedWorktreeDiscard(ctx context.Context, record WorktreeRecord, disposition string, dirtyFailure bool) (*WorkspaceResultRef, error) {
	lease, ok := record.LeaseReference()
	eligibleDisposition := record.RecoveryDisposition == disposition || (dirtyFailure && record.RecoveryDisposition == WorktreeRecoveryUnsettled)
	if !ok || record.State != worktreeRecordReady || !eligibleDisposition {
		return nil, fmt.Errorf("discard requires a ready %s acquisition", disposition)
	}
	if dirtyFailure && record.PreEntryDiscardVerified() {
		return nil, errors.New("dirty result conflicts with verified pre-entry workspace")
	}
	ws := managedWorkspaceFromRecord(record, lease)
	// Match the execution check's evidence support without requiring re-entry
	// readiness, which deliberately rejects inspection-only workspaces.
	if record.ExternalEffect == nil || (record.Version < worktreeRecordAttributionVersion && (record.Version != 4 || record.ExternalEffect.Status != "unstarted")) || record.ExternalEffectHeld() {
		return nil, errors.New("workspace external effects are not proven settled")
	}
	if err := checkEffectManifest(&record); err != nil {
		return nil, err
	}
	listing, err := managedGitRead(ctx, record.executionDir(), "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	root, err := canonicalWorktreePath(ws.RootDir)
	if err != nil {
		return nil, err
	}
	registered := false
	for _, entry := range strings.Split(listing, "\x00\x00") {
		path, properties, _ := strings.Cut(entry, "\x00")
		path, ok := strings.CutPrefix(path, "worktree ")
		if !ok {
			continue
		}
		if path, err = canonicalWorktreePath(path); err != nil || path != root {
			continue
		}
		registered = true
		for _, property := range strings.Split(properties, "\x00") {
			if property == "locked" || strings.HasPrefix(property, "locked ") {
				return nil, errors.New("git worktree is locked")
			}
		}
	}
	if !registered {
		return nil, errors.New("git worktree is not registered")
	}
	profile := inspectResult
	if dirtyFailure {
		profile = inspectResultReference
	}
	inspection, err := inspectManagedWorkspace(ctx, ws, lease, profile)
	if err == nil && record.PreEntryDiscardVerified() && (inspection.Dirty || inspection.Result.HeadCommit != record.BaseCommit) {
		return nil, errors.New("verified pre-entry checkout contains changes")
	}
	return inspection.Result, err
}

// FinalizeManagedWorktree removes only metadata after an authorized tree
// removal committed. Missing metadata is idempotent; changed records are retained.
func FinalizeManagedWorktree(ctx context.Context, base string, record WorktreeRecord) error {
	if _, ok := record.LeaseReference(); !ok {
		return errors.New("metadata finalization requires recorded acquisition identity")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	canonicalBase, err := canonicalWorktreePath(base)
	if err != nil {
		return err
	}
	group := filepath.Join(filepath.FromSlash(canonicalBase), fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(record.CommonDir)))))
	dir := filepath.Join(group, record.WorkspaceID)
	if !validManagedWorkspaceID(record.WorkspaceID) || record.RootDir != filepath.Join(dir, "tree") {
		return errors.New("invalid managed finalization identity")
	}
	if _, err := os.Lstat(record.RootDir); !os.IsNotExist(err) {
		return errors.New("cannot finalize a surviving tree")
	}
	unlockRecord, err := lockWorktreeRecordDirectory(ctx, record.CommonDir, record.WorkspaceID)
	if err != nil {
		return err
	}
	defer unlockRecord()
	path := filepath.Join(dir, worktreeRecordFileName)
	fresh, err := readWorktreeRecord(path)
	if os.IsNotExist(err) {
		if _, slotErr := os.Lstat(dir); os.IsNotExist(slotErr) {
			return nil
		}
	}
	if err != nil {
		return err
	}
	if fresh.ExternalEffectHeld() {
		return errors.New("external effect inspection hold")
	}
	if !fleetCleanupAllowed(ctx, fresh) {
		return errors.New("fleet workspace lacks cleanup authorization")
	}
	if !fresh.Equal(&record) {
		return errors.New("workspace record changed before metadata finalization")
	}
	if _, err := os.Lstat(filepath.Join(dir, worktreeQuarantineFileName)); !os.IsNotExist(err) {
		return errors.New("cannot finalize quarantined material")
	}
	canonicalDir, err := canonicalWorktreePath(dir)
	if err != nil {
		return err
	}
	if filepath.FromSlash(canonicalDir) != dir {
		return errors.New("managed finalization directory changed")
	}
	return finalizeManagedRecord(dir, group, path, fresh)
}

const worktreeActivityStaleFile = "activity-stale.json"

var staleWorktreeActivity sync.Map
var pendingWorktreeObservations struct {
	sync.Mutex
	roots map[string]int
}

// HoldWorkspaceObservation protects an unjoined physical writer. Successful
// renewal persistence cannot clear this independent hold; release grants no
// cleanup permission and forgets retired workspace identities.
func HoldWorkspaceObservation(root string) func() {
	pendingWorktreeObservations.Lock()
	if pendingWorktreeObservations.roots == nil {
		pendingWorktreeObservations.roots = make(map[string]int)
	}
	pendingWorktreeObservations.roots[root]++
	pendingWorktreeObservations.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			pendingWorktreeObservations.Lock()
			defer pendingWorktreeObservations.Unlock()
			pendingWorktreeObservations.roots[root]--
			if pendingWorktreeObservations.roots[root] == 0 {
				delete(pendingWorktreeObservations.roots, root)
			}
		})
	}
}

type workspaceRenewalRecordError struct {
	root string
	err  error
}

func (e *workspaceRenewalRecordError) Error() string {
	if e == nil {
		return "workspace renewal record error (nil)"
	}
	if e.err == nil {
		if e.root != "" {
			return fmt.Sprintf("workspace renewal record error for %q", e.root)
		}
		return "workspace renewal record error"
	}
	return e.err.Error()
}
func (e *workspaceRenewalRecordError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.err
}
func (e *workspaceRenewalRecordError) WorkspaceRoot() string {
	if e == nil {
		return ""
	}
	return e.root
}

// WorktreeRecordActivityStale refuses stale or unreadable activity evidence.
// The in-memory hold is mirrored beside the record for another process's scan;
// a failed mirror remains a local hold and is included in the renewal diagnostic.
func WorktreeRecordActivityStale(root string) bool {
	pendingWorktreeObservations.Lock()
	pending := pendingWorktreeObservations.roots[root] > 0
	pendingWorktreeObservations.Unlock()
	if pending {
		return true
	}
	if _, ok := staleWorktreeActivity.Load(root); ok {
		return true
	}
	_, err := os.Lstat(filepath.Join(filepath.Dir(root), worktreeActivityStaleFile))
	return !os.IsNotExist(err)
}
func markWorktreeActivityStale(root string, cause error) error {
	staleWorktreeActivity.Store(root, true)
	return writeWorktreeJSON(filepath.Join(filepath.Dir(root), worktreeActivityStaleFile), struct {
		Reason string `json:"reason"`
	}{cause.Error()})
}
func clearWorktreeActivityStale(root string) error {
	path := filepath.Join(filepath.Dir(root), worktreeActivityStaleFile)
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := syncWorktreeDirectory(filepath.Dir(root)); err != nil {
		return err
	}
	staleWorktreeActivity.Delete(root)
	return nil
}

// InspectManagedWorktreeEmptyDiscard checks the checkout of a failed acquisition.
// Its caller owns terminal and process evidence. The record digest alone cannot
// establish that no files or commits were added since discovery.
func InspectManagedWorktreeEmptyDiscard(ctx context.Context, record WorktreeRecord, attempt uint64) (*WorkspaceResultRef, error) {
	if _, ok := record.LeaseReference(); !ok || !validManagedWorkspaceID(record.WorkspaceID) {
		return nil, errors.New("missing managed identity")
	}
	common, err := worktreeCommonDirectory(ctx, filepath.FromSlash(record.SourceRoot))
	if err != nil || common != record.CommonDir {
		return nil, errors.New("managed source changed")
	}
	unlock, err := lockWorktreeCommonDirectory(ctx, common)
	if err != nil {
		return nil, err
	}
	defer unlock()
	fresh, err := readWorktreeRecord(filepath.Join(filepath.Dir(record.RootDir), worktreeRecordFileName))
	if err != nil || !record.Equal(fresh) {
		return nil, errors.New("workspace record changed")
	}
	ref := &WorkspaceResultRef{RepositoryCommonDir: common, Branch: "refs/heads/" + record.Branch, BaseCommit: record.BaseCommit, HeadCommit: record.BaseCommit}
	if err := checkEmptyDiscardLocked(ctx, record, *ref, attempt); err != nil {
		return nil, err
	}
	return ref, nil
}

// RemoveEmptyManagedWorktreeTree repeats the proof under the cleanup locks.
// As with RemoveManagedWorktreeTree, the caller retains removal authority.
func RemoveEmptyManagedWorktreeTree(ctx context.Context, base string, record WorktreeRecord, ref *WorkspaceResultRef, attempt uint64) error {
	return removeManagedWorktreeTree(ctx, base, record, nil, &attempt, ref)
}

func checkEmptyDiscardLocked(ctx context.Context, r WorktreeRecord, ref WorkspaceResultRef, attempt uint64) error {
	if r.State != worktreeRecordReady || r.RecoveryDisposition != WorktreeRecoveryUnsettled ||
		r.FleetPublication != nil || r.FleetRetentionReason != "" || r.LeaseBranchRetentionReason == UncommittedSnapshotReason ||
		r.ExternalEffectHeld() || r.ExternalEffect == nil || r.ExternalEffect.Status != "unchanged" ||
		WorktreeRecordActivityStale(r.RootDir) {
		return errors.New("workspace lacks settled empty discard evidence")
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(r.RootDir), worktreeQuarantineFileName)); !os.IsNotExist(err) {
		return errors.New("workspace quarantine status unsafe")
	}
	root, err := canonicalWorktreePath(r.RootDir)
	if err != nil || root != filepath.ToSlash(r.RootDir) || r.Branch != "weft/lease/"+r.WorkspaceID || ref.HeadCommit != r.BaseCommit {
		return errors.New("empty checkout identity changed")
	}
	m, err := readEffectManifest(&r)
	if err != nil || m.Incomplete || len(m.UnverifiedPacks) != 0 || m.Attempt != attempt {
		return errors.New("incomplete workspace attribution")
	}
	tip, err := readDirectLeaseTip(ctx, ref)
	if err != nil || tip != r.BaseCommit {
		return errors.New("lease branch moved")
	}
	if err := validateResultRef(ctx, &ref); err != nil {
		return err
	}
	if reason := leaseBranchHistoryReason(ctx, r, ref); reason != "" {
		return errors.New(string(reason))
	}
	if reason := inspectLeaseCheckout(ctx, r, ref, true); reason != "" {
		return errors.New(string(reason))
	}
	return nil
}
