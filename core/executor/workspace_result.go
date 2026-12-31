package executor

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// WorkspaceResultRef names a local delivery after its disposable tree is removed.
// BaseCommit is pinned at acquisition. HeadCommit is the checked Git object
// disclosed by the caller's result or recovery evidence. Both are full object
// IDs for comparing against the start. No remote durability is implied.
type WorkspaceResultRef struct {
	RepositoryCommonDir string `json:"repository_common_dir"`
	Branch              string `json:"branch"`
	BaseCommit          string `json:"base_commit"`
	HeadCommit          string `json:"head_commit"`
}

// ManagedWorkspaceIdentity carries the allocation's immutable evidence through
// provisioner wrappers. It is not serialized with Workspace or exposed in results.
type ManagedWorkspaceIdentity struct {
	storeID, executionID                                          string
	privateStore                                                  bool
	syncTip                                                       func(context.Context) error
	RunID                                                         string
	WorkspaceID, RootDir, RepositoryCommonDir, Branch, BaseCommit string
	Lease                                                         LeaseRef
	result                                                        *WorkspaceResultRef
	localLeaseBranch                                              bool
	// fleet is set only by a fleet provision; its result must be published.
	fleet *fleetGitPublication
}

// WorkspaceResultRecoveryError forbids a fallback report and destructive cleanup.
// Recovery material is kept for inspection; this is not a completed run.
type WorkspaceResultRecoveryError struct {
	RootDir string
	// Allocation identifies a live built-in tmpdir whose result was held before reporting.
	Allocation string
	Err        error
}

// WorkspaceResultUncommittedReason identifies the confirmed inspection failure
// that the taskless ad hoc authority can settle.
const WorkspaceResultUncommittedReason = "WORKSPACE_RESULT_UNCOMMITTED"

var errWorkspaceResultUncommitted = errors.New("managed result has uncommitted tracked or untracked changes")

func (e *WorkspaceResultRecoveryError) Error() string {
	if e == nil {
		return "workspace result recovery"
	}
	cause := "unknown cause"
	if e.Err != nil {
		cause = e.Err.Error()
	}
	if e.RootDir == "" {
		return fmt.Sprintf("workspace result recovery: %s", cause)
	}
	return fmt.Sprintf("workspace result recovery at %q: %s", e.RootDir, cause)
}
func (e *WorkspaceResultRecoveryError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// CaptureWorkspaceResult validates a managed acquisition before success entry or
// Complete preparation. Nonmanaged contracts have no result-ref requirement.
// Validation is under the existing repository lock and the live lease context.
func CaptureWorkspaceResult(ctx context.Context, ws *Workspace, lease LeaseRef) (*WorkspaceResultRef, error) {
	evidence, err := captureWorkspaceResultEvidence(ctx, ws, lease, resultForCompletion)
	return evidence.candidate, err
}

// CaptureCheckpointWorkspaceResult names a resumed managed checkpoint's result.
// The identity comes from the allocation record bound to the checkpoint's
// acquisition, never from the checkpoint itself, and capture delegates to
// CaptureWorkspaceResult under the checkpoint's grant. Every refusal is a
// WorkspaceResultRecoveryError. Only a managed resume calls this: a missing
// record is a refusal here, not a nonmanaged opt-out.
func CaptureCheckpointWorkspaceResult(ctx context.Context, cp *GateCheckpoint) (*WorkspaceResultRef, error) {
	record, err := checkpointWorktreeRecord(cp)
	if err != nil {
		root := ""
		if cp != nil {
			root = cp.WorkspacePath
		}
		return nil, &WorkspaceResultRecoveryError{RootDir: root, Err: fmt.Errorf("managed checkpoint record: %w", err)}
	}
	lease := LeaseRef{Token: cp.LeaseToken, Generation: cp.LeaseGeneration}
	return CaptureWorkspaceResult(ctx, managedWorkspaceFromRecord(*record, lease), lease)
}

// managedWorkspaceFromRecord rebuilds a managed acquisition's workspace and
// delivery identity from its allocation record, for callers that no longer
// hold the provisioner's workspace.
func managedWorkspaceFromRecord(record WorktreeRecord, lease LeaseRef) *Workspace {
	return &Workspace{
		RunID: record.RunID, ID: record.WorkspaceID, RootDir: record.RootDir,
		RepoURL: filepath.FromSlash(record.SourceRoot), TaskID: record.TaskID, Mode: ModeWorktree,
		ManagedIdentity: &ManagedWorkspaceIdentity{
			RunID: record.RunID, WorkspaceID: record.WorkspaceID, RootDir: record.RootDir,
			privateStore: record.PrivateStore, storeID: record.StoreID, executionID: record.ExecutionID, RepositoryCommonDir: record.CommonDir, Branch: "refs/heads/" + record.Branch,
			BaseCommit: record.BaseCommit, Lease: lease,
		},
	}
}

type workspaceResultPurpose uint8

const (
	resultForCompletion workspaceResultPurpose = iota
	resultForGate
	resultForNonSuccess
	resultForSnapshotFallback
	resultPreviouslyCaptured
)

// Evidence is disclosure, never authority. Only completion capture sets the
// teardown cache. Other purposes ignore any earlier successful capture.
type workspaceResultEvidence struct {
	candidate          *WorkspaceResultRef
	candidateValidated bool
	candidateObserved  bool
	candidateDirty     bool
	observationError   string
	snapshot           *SnapshotObservation
}

func captureWorkspaceResultEvidence(ctx context.Context, ws *Workspace, lease LeaseRef, purpose workspaceResultPurpose) (workspaceResultEvidence, error) {
	var evidence workspaceResultEvidence
	if ws == nil || ws.ManagedIdentity == nil {
		return evidence, nil
	}
	id := ws.ManagedIdentity
	if purpose == resultForNonSuccess || purpose == resultForSnapshotFallback || purpose == resultPreviouslyCaptured {
		evidence.candidate = &WorkspaceResultRef{RepositoryCommonDir: id.RepositoryCommonDir, Branch: id.Branch, BaseCommit: id.BaseCommit}
	}
	if purpose == resultPreviouslyCaptured {
		if id.result != nil {
			copy := *id.result
			evidence.candidate = &copy
			evidence.candidateValidated = true
		}
		return evidence, nil
	}
	timeout := worktreeLockTimeout
	if purpose == resultForNonSuccess || purpose == resultForSnapshotFallback {
		timeout = time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	profile := inspectResult
	if purpose == resultForSnapshotFallback {
		profile = inspectResultReference
	}
	if purpose == resultForCompletion || purpose == resultForGate {
		profile = inspectResultForUse
	}
	inspection, err := inspectManagedWorkspace(ctx, ws, lease, profile)
	if err == nil && purpose == resultForCompletion && inspection.Dirty {
		err = errWorkspaceResultUncommitted
	}
	if err != nil {
		if purpose == resultForNonSuccess || purpose == resultForSnapshotFallback {
			evidence.observationError, _ = NormalizeFailureMessage(err.Error())
			return evidence, nil
		}
		return evidence, &WorkspaceResultRecoveryError{RootDir: ws.RootDir, Err: err}
	}
	evidence.candidate = inspection.Result
	evidence.candidateDirty = inspection.Dirty
	if purpose == resultForCompletion {
		copy := *inspection.Result
		id.result = &copy
		evidence.candidateValidated = true
	} else {
		evidence.candidateObserved = true
	}
	return evidence, nil
}

// ValidateWorkspaceResultRef checks that a named snapshot is still the branch
// head, readable and descended from its pinned base. Callers that mutate Git
// metadata hold the repository lock; this does not prevent arbitrary external Git.
func ValidateWorkspaceResultRef(ctx context.Context, ref *WorkspaceResultRef) error {
	ctx, cancel := context.WithTimeout(ctx, worktreeLockTimeout)
	defer cancel()
	if err := validateResultRef(ctx, ref); err != nil {
		return &WorkspaceResultRecoveryError{Err: err}
	}
	return nil
}
func validateResultRef(ctx context.Context, ref *WorkspaceResultRef) error {
	if ref == nil || !filepath.IsAbs(ref.RepositoryCommonDir) || !strings.HasPrefix(ref.Branch, "refs/heads/weft/lease/") || !validResultObjectID(ref.BaseCommit) || !validResultObjectID(ref.HeadCommit) {
		return errors.New("invalid managed result reference")
	}
	repo := ref.RepositoryCommonDir
	// Batch object peeling and branch resolution without caching any ref facts.
	// This runs again after status, retaining the moved-ref/reachability recheck.
	snapshot, err := managedGitRead(ctx, repo, "rev-parse", ref.BaseCommit+"^{commit}", ref.HeadCommit+"^{commit}", ref.Branch+"^{commit}")
	if err != nil {
		return fmt.Errorf("managed result base/head/branch is unreadable: %w", err)
	}
	parts := strings.Split(snapshot, "\n")
	if len(parts) != 3 || parts[0] != ref.BaseCommit || parts[1] != ref.HeadCommit {
		return errors.New("managed result base/head must name complete commits")
	}
	if parts[2] != ref.HeadCommit {
		return errors.New("managed result branch moved away from captured head")
	}
	if _, err := managedGitRead(ctx, repo, "merge-base", "--is-ancestor", ref.BaseCommit, ref.HeadCommit); err != nil {
		return fmt.Errorf("managed result head does not descend from base: %w", err)
	}
	return nil
}
func validResultObjectID(value string) bool {
	data, err := hex.DecodeString(value)
	return err == nil && (len(data) == 20 || len(data) == 32) && strings.ToLower(value) == value
}
