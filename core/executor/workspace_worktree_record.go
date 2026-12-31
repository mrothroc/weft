package executor

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"
	"wefthq.dev/weft/core/jsonstrict"
)

const (
	// WorktreeRecordVersion is the schema emitted for new managed workspace records.
	WorktreeRecordVersion            = 9
	worktreeFleetVersion             = 8
	worktreeRecordPreEntryVersion    = 6
	worktreeRecordLeaseBranchVersion = 7
	worktreeRecordAttributionVersion = 5
	worktreeRecordFileName           = "record.json"
	worktreeQuarantineFileName       = "quarantine.json"
	worktreeRecordAllocating         = "allocating"
	worktreeRecordReady              = "ready"
)

// errWorktreeRecordVersion marks a record whose version is absent or not a
// supported schema. Cleanup quarantines such a record rather than inferring
// ownership or retention semantics it cannot interpret.
var errWorktreeRecordVersion = errors.New("workspace record version unsupported")

// WorktreeRecord is the durable identity of an opt-in managed workspace.
// Version identifies a closed schema: unknown fields are rejected so cleanup
// quarantines records whose ownership or retention semantics it cannot interpret.
type WorktreeRecord struct {
	StoreID              string                  `json:"store_id,omitempty"`
	ExecutionID          string                  `json:"execution_id,omitempty"`
	PrivateStore         bool                    `json:"private_store,omitempty"`
	FleetPublication     *fleetPublicationIntent `json:"fleet_publication,omitempty"`
	FleetRetentionReason FleetRetentionReason    `json:"fleet_retention_reason,omitempty"`
	ExternalEffect       *ExternalEffectRecord   `json:"external_effect,omitempty"`
	RunID                string                  `json:"run_id"`
	Version              int                     `json:"version"`
	WorkspaceID          string                  `json:"workspace_id"`
	RootDir              string                  `json:"root"`
	CommonDir            string                  `json:"common_dir"`
	BaseCommit           string                  `json:"base_commit"`
	Branch               string                  `json:"branch"`
	CreatedAt            time.Time               `json:"created_at"`
	State                string                  `json:"state"`

	LeaseToken            string        `json:"lease_token"`
	LeaseGeneration       string        `json:"lease_generation"`
	TaskID                string        `json:"task_id"`
	SourceRoot            string        `json:"source_root"`
	HeartbeatInterval     time.Duration `json:"heartbeat_interval"`
	LastRenewalServerTime time.Time     `json:"last_renewal_server_time"`
	RecoveryDisposition   string        `json:"recovery_disposition"`
	RecoveryCause         string        `json:"recovery_cause,omitempty"`
	EntryClosed           bool          `json:"entry_closed,omitempty"`
	OwnerVerifiedPreEntry *LeaseRef     `json:"owner_verified_pre_entry,omitempty"`

	LeaseBranchRetentionReason LeaseBranchRetentionReason `json:"lease_branch_retention_reason,omitempty"`
}

// Equal compares the full record for recovery and cleanup fences. Optional
// evidence compares by value, with nil distinct from a present zero value.
func (r *WorktreeRecord) Equal(other *WorktreeRecord) bool {
	if r == nil || other == nil {
		return r == other
	}
	sameEffect := r.ExternalEffect == nil && other.ExternalEffect == nil ||
		r.ExternalEffect != nil && other.ExternalEffect != nil && *r.ExternalEffect == *other.ExternalEffect
	samePreEntry := r.OwnerVerifiedPreEntry == nil && other.OwnerVerifiedPreEntry == nil ||
		r.OwnerVerifiedPreEntry != nil && other.OwnerVerifiedPreEntry != nil && *r.OwnerVerifiedPreEntry == *other.OwnerVerifiedPreEntry
	// Keep the prior snapshot comparison for these timestamps, including
	// their stored offsets, across separately decoded records.
	return r.StoreID == other.StoreID && r.ExecutionID == other.ExecutionID && r.PrivateStore == other.PrivateStore && r.FleetPublication.Equal(other.FleetPublication) && r.FleetRetentionReason == other.FleetRetentionReason &&
		sameEffect && r.RunID == other.RunID && r.Version == other.Version &&
		r.WorkspaceID == other.WorkspaceID && r.RootDir == other.RootDir && r.CommonDir == other.CommonDir &&
		r.BaseCommit == other.BaseCommit && r.Branch == other.Branch &&
		reflect.DeepEqual(r.CreatedAt, other.CreatedAt) && r.State == other.State &&
		r.LeaseToken == other.LeaseToken && r.LeaseGeneration == other.LeaseGeneration &&
		r.TaskID == other.TaskID && r.SourceRoot == other.SourceRoot && r.HeartbeatInterval == other.HeartbeatInterval &&
		reflect.DeepEqual(r.LastRenewalServerTime, other.LastRenewalServerTime) &&
		r.RecoveryDisposition == other.RecoveryDisposition && r.RecoveryCause == other.RecoveryCause &&
		r.EntryClosed == other.EntryClosed && samePreEntry && r.LeaseBranchRetentionReason == other.LeaseBranchRetentionReason
}

type worktreeRecordV7 struct {
	LeaseBranchRetentionReason LeaseBranchRetentionReason `json:"lease_branch_retention_reason,omitempty"`
	worktreeRecordV6
}

type worktreeRecordV6 struct {
	RecoveryCause         string    `json:"recovery_cause,omitempty"`
	EntryClosed           bool      `json:"entry_closed,omitempty"`
	OwnerVerifiedPreEntry *LeaseRef `json:"owner_verified_pre_entry,omitempty"`
	worktreeRecordV5
}

func (r worktreeRecordV6) current() WorktreeRecord {
	record := r.worktreeRecordV5.current()
	record.RunID, record.ExternalEffect = r.RunID, r.ExternalEffect
	record.RecoveryCause, record.EntryClosed, record.OwnerVerifiedPreEntry = r.RecoveryCause, r.EntryClosed, r.OwnerVerifiedPreEntry
	return record
}

type worktreeRecordV5 struct {
	ExternalEffect *ExternalEffectRecord `json:"external_effect,omitempty"`
	worktreeRecordV3
}

type worktreeRecordV3 struct {
	RunID string `json:"run_id"`
	worktreeRecordV2
}

type worktreeRecordV2 struct {
	Version     int       `json:"version"`
	WorkspaceID string    `json:"workspace_id"`
	RootDir     string    `json:"root"`
	CommonDir   string    `json:"common_dir"`
	BaseCommit  string    `json:"base_commit"`
	Branch      string    `json:"branch"`
	CreatedAt   time.Time `json:"created_at"`
	State       string    `json:"state"`

	LeaseToken            string        `json:"lease_token"`
	LeaseGeneration       string        `json:"lease_generation"`
	TaskID                string        `json:"task_id"`
	SourceRoot            string        `json:"source_root"`
	HeartbeatInterval     time.Duration `json:"heartbeat_interval"`
	LastRenewalServerTime time.Time     `json:"last_renewal_server_time"`
	RecoveryDisposition   string        `json:"recovery_disposition"`
}

func (r WorktreeRecord) v2() worktreeRecordV2 {
	return worktreeRecordV2{Version: r.Version, WorkspaceID: r.WorkspaceID, RootDir: r.RootDir, CommonDir: r.CommonDir, BaseCommit: r.BaseCommit, Branch: r.Branch, CreatedAt: r.CreatedAt, State: r.State, LeaseToken: r.LeaseToken, LeaseGeneration: r.LeaseGeneration, TaskID: r.TaskID, SourceRoot: r.SourceRoot, HeartbeatInterval: r.HeartbeatInterval, LastRenewalServerTime: r.LastRenewalServerTime, RecoveryDisposition: r.RecoveryDisposition}
}
func (r worktreeRecordV2) current() WorktreeRecord {
	return WorktreeRecord{Version: r.Version, WorkspaceID: r.WorkspaceID, RootDir: r.RootDir, CommonDir: r.CommonDir, BaseCommit: r.BaseCommit, Branch: r.Branch, CreatedAt: r.CreatedAt, State: r.State, LeaseToken: r.LeaseToken, LeaseGeneration: r.LeaseGeneration, TaskID: r.TaskID, SourceRoot: r.SourceRoot, HeartbeatInterval: r.HeartbeatInterval, LastRenewalServerTime: r.LastRenewalServerTime, RecoveryDisposition: r.RecoveryDisposition}
}

type worktreeRecordV1 struct {
	Version     int       `json:"version"`
	WorkspaceID string    `json:"workspace_id"`
	RootDir     string    `json:"root"`
	CommonDir   string    `json:"common_dir"`
	BaseCommit  string    `json:"base_commit"`
	Branch      string    `json:"branch"`
	CreatedAt   time.Time `json:"created_at"`
	State       string    `json:"state"`
}

// Recovery dispositions describe evidence, not authority to delete. A live
// lease and unresolved recovery holds still protect a cleanup-ready workspace.
const (
	// WorktreeUnpublished is allocation evidence, never a runner disposition.
	WorktreeUnpublished       = "unpublished"
	WorktreeRecoveryUnsettled = "recovery-unsettled"
	WorktreeInspectionOnly    = "inspection-only"
	WorktreeCleanupReady      = "cleanup-ready"
)

// LeaseReference returns recorded identity only. Active lease authority must be
// checked separately; a legacy record cannot acquire identity by inference.
func (r WorktreeRecord) LeaseReference() (LeaseRef, bool) {
	if r.Version < 2 || r.Version > WorktreeRecordVersion || r.LeaseToken == "" || r.LeaseGeneration == "" {
		return LeaseRef{}, false
	}
	return LeaseRef{Token: r.LeaseToken, Generation: r.LeaseGeneration}, true
}

func (r WorktreeRecord) legacy() worktreeRecordV1 {
	return worktreeRecordV1{r.Version, r.WorkspaceID, r.RootDir, r.CommonDir, r.BaseCommit, r.Branch, r.CreatedAt, r.State}
}

func validManagedWorkspaceID(id string) bool {
	data, err := hex.DecodeString(id)
	return err == nil && len(data) == 16 && strings.ToLower(id) == id
}

func readWorktreeRecord(path string) (*WorktreeRecord, error) {
	return readWorktreeRecordAtMost(path, WorktreeRecordVersion)
}

func readWorktreeRecordAtMost(path string, maxVersion int) (*WorktreeRecord, error) {
	stat, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !stat.Mode().IsRegular() || stat.Mode().Perm()&0077 != 0 {
		return nil, errors.New("workspace record is not an owner-only regular file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if err := jsonstrict.Validate(data); err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	for key := range fields {
		if key != "version" && strings.EqualFold(key, "version") {
			return nil, &jsonstrict.Error{Rule: "field_case", Path: "$." + key}
		}
	}
	rawVersion, ok := fields["version"]
	if !ok {
		return nil, fmt.Errorf("%w: missing workspace record version", errWorktreeRecordVersion)
	}
	var version struct{ Version int }
	if err := json.Unmarshal(rawVersion, &version.Version); err != nil {
		return nil, err
	}
	if version.Version > maxVersion {
		return nil, fmt.Errorf("%w: unsupported workspace record version %d", errWorktreeRecordVersion, version.Version)
	}

	var record WorktreeRecord
	var target any = &record
	var legacy worktreeRecordV1
	var previous worktreeRecordV2
	var v3 worktreeRecordV3
	var v4 worktreeRecordV4
	var v5 worktreeRecordV5
	var v6 worktreeRecordV6
	var v7 worktreeRecordV7
	switch version.Version {
	case 1:
		target = &legacy
	case 2:
		target = &previous
	case 3:
		target = &v3
	case 4:
		target = &v4
	case worktreeRecordAttributionVersion:
		target = &v5
	case worktreeRecordPreEntryVersion:
		target = &v6
	case worktreeRecordLeaseBranchVersion:
		target = &v7
	case worktreeFleetVersion:
		for _, name := range []string{"private_store", "store_id", "execution_id"} {
			if _, ok := fields[name]; ok {
				return nil, errWorktreeRecordVersion
			}
		}
	case WorktreeRecordVersion:
	default:
		return nil, fmt.Errorf("%w: unsupported workspace record version %d", errWorktreeRecordVersion, version.Version)
	}
	if err := jsonstrict.Decode(data, target); err != nil {
		return nil, err
	}

	if version.Version == 1 {
		// The closed v1 decoder rejects lease keys before this conversion. No
		// identity or activity is inferred when loading legacy records.
		record = WorktreeRecord{Version: legacy.Version, WorkspaceID: legacy.WorkspaceID, RootDir: legacy.RootDir, CommonDir: legacy.CommonDir, BaseCommit: legacy.BaseCommit, Branch: legacy.Branch, CreatedAt: legacy.CreatedAt, State: legacy.State}
	} else {
		if version.Version == 2 {
			record = previous.current()
		}
		if version.Version == 3 {
			record = v3.current()
			record.RunID = v3.RunID
		}
		if version.Version == 4 {
			record = v4.current()
		}
		if version.Version == worktreeRecordAttributionVersion {
			record = v5.current()
			record.RunID, record.ExternalEffect = v5.RunID, v5.ExternalEffect
		}
		if version.Version == worktreeRecordPreEntryVersion {
			record = v6.current()
		}
		if version.Version == worktreeRecordLeaseBranchVersion {
			record = v7.current()
			record.LeaseBranchRetentionReason = v7.LeaseBranchRetentionReason
		}
		_, ok := record.LeaseReference()
		if !ok || (record.Version == 2 && record.TaskID == "") || (record.Version >= 3 && strings.TrimSpace(record.RunID) == "") || !filepath.IsAbs(record.SourceRoot) || record.HeartbeatInterval <= 0 || record.LastRenewalServerTime.IsZero() || (record.RecoveryDisposition != WorktreeUnpublished && record.RecoveryDisposition != WorktreeRecoveryUnsettled && record.RecoveryDisposition != WorktreeInspectionOnly && record.RecoveryDisposition != WorktreeCleanupReady) {
			return nil, errors.New("invalid managed workspace lease evidence")
		}
	}
	if record.RecoveryDisposition == WorktreeUnpublished && record.State != worktreeRecordAllocating {
		return nil, errors.New("unpublished workspace must still be allocating")
	}
	commit, err := hex.DecodeString(record.BaseCommit)
	if !validManagedWorkspaceID(record.WorkspaceID) || !filepath.IsAbs(record.RootDir) || !filepath.IsAbs(record.CommonDir) || record.CreatedAt.IsZero() || record.Branch != "weft/lease/"+record.WorkspaceID || err != nil || (len(commit) != 20 && len(commit) != 32) || (record.State != worktreeRecordAllocating && record.State != worktreeRecordReady) {
		return nil, errors.New("invalid or unsupported workspace record")
	}
	if record.Version >= 4 && !record.ExternalEffect.valid() {
		return nil, errors.New("invalid external effect evidence")
	}
	if record.Version >= worktreeRecordAttributionVersion && record.ExternalEffect.Status != "unstarted" && !record.ExternalEffect.attributed() {
		return nil, errors.New("missing attribution evidence")
	}
	if _, present := fields["recovery_cause"]; present && !knownWorktreeRecoveryCause(record.RecoveryCause) {
		return nil, errors.New("invalid managed workspace recovery cause")
	}
	if _, present := fields["lease_branch_retention_reason"]; present && !record.validLeaseBranchRetention() {
		return nil, errors.New("invalid lease branch retention evidence")
	}
	if record.EntryClosed && (record.ExternalEffect == nil || record.ExternalEffect.Status != "unstarted") {
		return nil, errors.New("invalid managed workspace entry closure")
	}
	if _, present := fields["owner_verified_pre_entry"]; present && !record.validPreEntryProofShape() {
		return nil, errors.New("invalid managed workspace pre-entry proof")
	}
	if err := record.validateLayout(); err != nil {
		return nil, err
	}
	return &record, nil
}

func (r WorktreeRecord) validateLayout() error {
	if !r.PrivateStore {
		if r.StoreID != "" || r.ExecutionID != "" {
			return errWorktreeRecordVersion
		}
		return r.validateFleetPublication()
	}
	if r.Version != WorktreeRecordVersion || r.FleetPublication != nil || r.FleetRetentionReason != "" {
		return errWorktreeRecordVersion
	}
	if r.ExecutionID != "" && (r.StoreID == "" || r.ExecutionID == r.StoreID) {
		return errors.New("invalid private Git directory identities")
	}
	if r.State == worktreeRecordReady && r.ExecutionID == "" {
		return errors.New("ready private repository lacks directory identity")
	}
	return nil
}

func writeWorktreeRecord(path string, record WorktreeRecord) error {
	// Validate the schema before any field semantics: an unknown version must be
	// refused with the reader's sentinel, never silently rewritten in the current
	// shape, because recovery reads back exactly what was written.
	switch record.Version {
	case 1, 2, 3, 4, worktreeRecordAttributionVersion, worktreeRecordPreEntryVersion, worktreeRecordLeaseBranchVersion, worktreeFleetVersion, WorktreeRecordVersion:
	default:
		return fmt.Errorf("%w: unsupported workspace record version %d", errWorktreeRecordVersion, record.Version)
	}
	if record.Version >= 3 && strings.TrimSpace(record.RunID) == "" {
		return errors.New("managed record requires run identity")
	}
	if record.Version < 4 && record.ExternalEffect != nil {
		return errors.New("legacy record cannot carry external effect evidence")
	}
	if record.RecoveryCause != "" && (record.Version < worktreeRecordPreEntryVersion || !knownWorktreeRecoveryCause(record.RecoveryCause)) {
		return errors.New("invalid managed workspace recovery cause")
	}
	if record.EntryClosed && (record.Version < worktreeRecordPreEntryVersion || record.ExternalEffect == nil || record.ExternalEffect.Status != "unstarted") {
		return errors.New("invalid managed workspace entry closure")
	}
	if record.OwnerVerifiedPreEntry != nil && !record.validPreEntryProofShape() {
		return errors.New("invalid managed workspace pre-entry proof")
	}
	if record.LeaseBranchRetentionReason != "" && !record.validLeaseBranchRetention() {
		return errors.New("invalid lease branch retention evidence")
	}
	if err := record.validateLayout(); err != nil {
		return err
	}
	switch record.Version {
	case 1:
		return writeWorktreeJSON(path, record.legacy())
	case 2:
		if record.RunID != "" {
			return errors.New("v2 cannot carry run identity")
		}
		return writeWorktreeJSON(path, record.v2())
	case 4:
		return writeWorktreeJSON(path, record.v4())
	default:
		return writeWorktreeJSON(path, record)
	}
}

func (r WorktreeRecord) validLeaseBranchRetention() bool {
	return r.Version >= worktreeRecordLeaseBranchVersion && r.Version <= WorktreeRecordVersion && r.State == worktreeRecordReady &&
		(r.RecoveryDisposition == WorktreeInspectionOnly || r.RecoveryDisposition == WorktreeRecoveryUnsettled) &&
		r.LeaseBranchRetentionReason.valid()
}

// writeWorktreeJSON persists the file before replacing its name, then persists
// the parent directory. Never truncate an existing recovery record in place.
func writeWorktreeJSON(path string, value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".record-*")
	if err != nil {
		return err
	}
	temp := file.Name()
	defer func() { _ = os.Remove(temp) }()
	if _, err := file.Write(append(data, '\n')); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temp, path); err != nil {
		return err
	}
	return syncWorktreeDirectory(filepath.Dir(path))
}

func syncWorktreeDirectory(path string) error {
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return dir.Sync()
}

// quarantineWorktreeRecord retains the root in place. Renaming only the record
// avoids breaking Git's registration or relocating inspection material.
func quarantineWorktreeRecord(dir string, cause error) error {
	marker := filepath.Join(dir, worktreeQuarantineFileName)
	if _, err := os.Lstat(marker); err == nil {
		return fmt.Errorf("managed workspace quarantined at %q: %w", marker, cause)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect workspace quarantine: %w", err)
	}
	path := filepath.Join(dir, worktreeRecordFileName)
	if _, err := os.Lstat(path); err == nil {
		id, err := generateID()
		if err != nil {
			return err
		}
		if err := os.Rename(path, path+".quarantine-"+id); err != nil {
			return fmt.Errorf("quarantine workspace record: %w", err)
		}
		if err := syncWorktreeDirectory(dir); err != nil {
			return fmt.Errorf("persist workspace quarantine: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("inspect workspace record for quarantine: %w", err)
	}
	diagnostic := struct {
		Reason    string    `json:"reason"`
		CreatedAt time.Time `json:"created_at"`
	}{cause.Error(), time.Now().UTC()}
	if err := writeWorktreeJSON(marker, diagnostic); err != nil {
		return fmt.Errorf("persist workspace quarantine diagnostic: %w", err)
	}
	return fmt.Errorf("managed workspace quarantined at %q: %w", marker, cause)
}
