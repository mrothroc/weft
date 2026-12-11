package executor

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	effectRecoveryGitBudget  = 250 * time.Millisecond
	effectRecoveryScanBudget = 250 * time.Millisecond
	effectRecoveryLockBudget = 250 * time.Millisecond
)

// ManagedEffectRecoveryKey names the original acquisition independently of the
// generation the grant owner reserves to fence it.
type ManagedEffectRecoveryKey struct {
	Lease         LeaseRef
	RunID, TaskID string
	Attempt       uint64
}

// ManagedEffectRecoverySlot retains the record writer lock across retirement
// and the provider's classification transaction.
type ManagedEffectRecoverySlot struct {
	key                            ManagedEffectRecoveryKey
	path, root, source, common, id string
	unlock                         func()
}

// LockManagedEffectRecovery locates the exact slot using only record headers.
// The caller verifies the original host before calling and keeps the returned
// lock until the retired decision commits.
func LockManagedEffectRecovery(ctx context.Context, base, source string, key ManagedEffectRecoveryKey) (*ManagedEffectRecoverySlot, string) {
	common, reason := managedEffectRecoveryCommon(ctx, base, source, key)
	if reason != "" {
		return nil, reason
	}
	scanCtx, cancelScan := context.WithTimeout(ctx, effectRecoveryScanBudget)
	candidate, reason := findManagedEffectRecoverySlot(scanCtx, filepath.ToSlash(source), common, base, key)
	scanTimedOut := errors.Is(scanCtx.Err(), context.DeadlineExceeded)
	cancelScan()
	if scanTimedOut {
		return nil, "runtime_directory_scan_timeout"
	}
	if candidate == nil {
		return nil, reason
	}
	return lockManagedEffectRecoverySlot(ctx, candidate)
}

// LockManagedPreEntryRecovery addresses the exact tree saved by a committed
// decision without searching other acquisitions' records.
func LockManagedPreEntryRecovery(ctx context.Context, base, source, root string, key ManagedEffectRecoveryKey) (*ManagedEffectRecoverySlot, string) {
	common, reason := managedEffectRecoveryCommon(ctx, base, source, key)
	if reason != "" {
		return nil, reason
	}
	dir := filepath.Dir(root)
	id := filepath.Base(dir)
	group := managedEffectRecoveryGroup(base, common)
	if !validManagedWorkspaceID(id) || root != filepath.Join(group, id, "tree") ||
		!privateRecoveryDirectory(base) || !privateRecoveryDirectory(group) {
		return nil, "record_identity_conflict"
	}
	return lockManagedEffectRecoverySlot(ctx, &ManagedEffectRecoverySlot{
		key: key, path: filepath.Join(dir, worktreeRecordFileName), root: root, source: filepath.ToSlash(source), common: common, id: id,
	})
}

func managedEffectRecoveryCommon(ctx context.Context, base, source string, key ManagedEffectRecoveryKey) (string, string) {
	if !filepath.IsAbs(base) || !filepath.IsAbs(source) || key.Lease.Token == "" || key.Lease.Generation == "" || key.RunID == "" || key.Attempt == 0 {
		return "", "runtime_locator_unavailable"
	}
	cleanBase, err := canonicalWorktreePath(base)
	if err != nil || cleanBase != filepath.ToSlash(base) {
		return "", "runtime_locator_unavailable"
	}
	cleanSource, err := canonicalWorktreePath(source)
	if err != nil || cleanSource != filepath.ToSlash(source) {
		return "", "runtime_locator_unavailable"
	}
	gitCtx, cancelGit := context.WithTimeout(ctx, effectRecoveryGitBudget)
	common, err := worktreeCommonDirectory(gitCtx, source)
	gitTimedOut := errors.Is(gitCtx.Err(), context.DeadlineExceeded)
	cancelGit()
	if gitTimedOut {
		return "", "runtime_git_timeout"
	}
	if err != nil || ValidateManagedWorktreeLocation(source, common, base) != nil {
		return "", "runtime_locator_unavailable"
	}
	return common, ""
}

type nonblockingEffectRecoveryLockKey struct{}

// WithNonblockingEffectRecoveryLock lets an allocator skip a busy recovery
// record. Location and inventory probes retain their existing deadlines.
func WithNonblockingEffectRecoveryLock(ctx context.Context) context.Context {
	return context.WithValue(ctx, nonblockingEffectRecoveryLockKey{}, true)
}

const EffectRecoveryRecordBusy = "record_lock_busy"

func lockManagedEffectRecoverySlot(ctx context.Context, candidate *ManagedEffectRecoverySlot) (*ManagedEffectRecoverySlot, string) {
	lockCtx, cancelLock := context.WithTimeout(ctx, effectRecoveryLockBudget)
	defer cancelLock()
	unlock, err := lockWorktreeRecordDirectory(lockCtx, candidate.common, candidate.id)
	if errors.Is(err, errWorktreeLockBusy) {
		return nil, EffectRecoveryRecordBusy
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return nil, "record_lock_timeout"
	}
	if err != nil {
		return nil, "record_lock_unavailable"
	}
	candidate.unlock = unlock
	return candidate, ""
}

func managedEffectRecoveryGroup(base, common string) string {
	return filepath.Join(base, fmt.Sprintf("%x", sha256.Sum256([]byte(filepath.ToSlash(common)))))
}

func findManagedEffectRecoverySlot(ctx context.Context, cleanSource, common, base string, key ManagedEffectRecoveryKey) (*ManagedEffectRecoverySlot, string) {
	group := managedEffectRecoveryGroup(base, common)
	if !privateRecoveryDirectory(base) || !privateRecoveryDirectory(group) {
		return nil, "runtime_locator_unavailable"
	}
	entries, err := os.ReadDir(group)
	if err != nil {
		return nil, "runtime_locator_unavailable"
	}
	var candidate *ManagedEffectRecoverySlot
	for _, entry := range entries {
		if ctx.Err() != nil {
			return nil, "runtime_locator_unavailable"
		}
		id := entry.Name()
		if !validManagedWorkspaceID(id) {
			continue
		}
		// This unlocked scan races sibling acquisitions: another slot can be
		// created or finalized between ReadDir and here. An absent slot or record
		// cannot be the key's slot at that instant, so skip it. If the key's own
		// record is absent the scan still ends in record_missing, which holds the
		// effect like any other gap. Every other unreadable slot keeps the lookup
		// fail-closed.
		dir := filepath.Join(group, id)
		info, err := os.Lstat(dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, "record_unreadable"
		}
		if !info.IsDir() || info.Mode().Perm() != 0700 {
			return nil, "record_unreadable"
		}
		path := filepath.Join(dir, worktreeRecordFileName)
		raw, err := readEffectFile(path, 1<<20, true)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return nil, "record_unreadable"
		}
		var header struct {
			LeaseToken      string `json:"lease_token"`
			LeaseGeneration string `json:"lease_generation"`
		}
		if err := json.Unmarshal(raw, &header); err != nil {
			return nil, "record_unreadable"
		}
		if header.LeaseToken != key.Lease.Token || header.LeaseGeneration != key.Lease.Generation {
			continue
		}
		if candidate != nil {
			return nil, "record_identity_conflict"
		}
		candidate = &ManagedEffectRecoverySlot{key: key, path: path, root: filepath.Join(dir, "tree"), source: cleanSource, common: common, id: id}
	}
	if candidate == nil {
		return nil, "record_missing"
	}
	return candidate, ""
}

func privateRecoveryDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode().Perm() == 0700
}

func (s *ManagedEffectRecoverySlot) Close() { s.unlock() }

// WorktreePath identifies the locked record's tree for durable owner recovery.
func (s *ManagedEffectRecoverySlot) WorktreePath() string { return s.root }

func (s *ManagedEffectRecoverySlot) retiredRecord() (*WorktreeRecord, string) {
	dir := filepath.Dir(s.path)
	canonical, err := canonicalWorktreePath(dir)
	if err != nil || canonical != filepath.ToSlash(dir) || !privateRecoveryDirectory(dir) {
		return nil, "record_unreadable"
	}
	tree, err := os.Lstat(s.root)
	if err != nil || !tree.IsDir() {
		return nil, "record_unreadable"
	}
	record, err := readWorktreeRecord(s.path)
	if err != nil {
		return nil, "record_unreadable"
	}
	ref, known := record.LeaseReference()
	if !known || ref != s.key.Lease || record.TaskID != s.key.TaskID || record.RunID != s.key.RunID ||
		record.WorkspaceID != s.id || record.RootDir != s.root || record.SourceRoot != s.source ||
		record.CommonDir != s.common || record.State != worktreeRecordReady {
		return nil, "record_identity_conflict"
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(s.path), worktreeQuarantineFileName)); !os.IsNotExist(err) {
		return nil, "record_unreadable"
	}
	return record, ""
}

// AssessRetired checks the exact ready record once the provider has durably
// retired the generation. An empty reason is usable pre-entry proof.
func (s *ManagedEffectRecoverySlot) AssessRetired() string {
	record, reason := s.retiredRecord()
	if reason != "" {
		return reason
	}
	if record.RecoveryCause != "" {
		return record.RecoveryCause
	}
	effect := record.ExternalEffect
	if effect == nil {
		return "record_evidence_unavailable"
	}
	switch effect.Status {
	case "pending":
		return "unsettled_invocation"
	case "unchanged", "violation":
		manifest, err := readEffectManifest(record)
		if err != nil || manifest.Attempt != s.key.Attempt {
			return "attribution_unavailable"
		}
		return "engine_observation_recorded"
	case "unstarted":
		if record.OwnerVerifiedPreEntry != nil && *record.OwnerVerifiedPreEntry != s.key.Lease {
			return "record_identity_conflict"
		}
		if record.EntryClosed {
			return ""
		}
		record.Version = WorktreeRecordVersion
		record.EntryClosed = true
		record.RecoveryDisposition = WorktreeInspectionOnly
		if err := writeWorktreeRecord(s.path, *record); err != nil {
			return "record_closure_unavailable"
		}
		return ""
	default:
		return "record_evidence_unavailable"
	}
}

// RecordVerifiedPreEntry is called by the grant owner after its exact
// pre-entry decision commits, with this slot's writer lock still held.
func (s *ManagedEffectRecoverySlot) RecordVerifiedPreEntry() error {
	record, reason := s.retiredRecord()
	if reason != "" {
		return errors.New(reason)
	}
	if record.OwnerVerifiedPreEntry != nil {
		if record.PreEntryDiscardVerified() {
			return nil
		}
		return errors.New("existing pre-entry proof conflicts with the retired grant")
	}
	ref := s.key.Lease
	record.OwnerVerifiedPreEntry = &ref
	if !record.PreEntryDiscardVerified() {
		return errors.New("record does not carry the verified entry closure")
	}
	return writeWorktreeRecord(s.path, *record)
}
