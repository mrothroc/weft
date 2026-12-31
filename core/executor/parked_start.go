package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const ParkEvidenceKey = "park_v1"

// ParkEvidence supplements the observed branch, head and workflow cursor.
// It carries no authority. The provider must verify the acquisition independently.
type ParkEvidence struct {
	Version          int           `json:"version"`
	RunID            string        `json:"run_id"`
	Placement        string        `json:"placement"`
	Attempt          uint64        `json:"attempt"`
	Generation       string        `json:"generation"`
	ExecutionID      string        `json:"execution_id"`
	DefinitionSHA256 string        `json:"definition_sha256"`
	Mode             ExecutionMode `json:"mode"`
	BaseCommit       string        `json:"base_commit"`
	CommonSHA256     string        `json:"common_sha256"`
}

func parkHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func parkDigest(s string) bool { return len(s) == 64 && validResultObjectID(s) }
func parkName(s string) bool {
	return len(s) <= 1024 && strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0) && utf8.ValidString(s)
}

func (e ParkEvidence) Valid() bool {
	return e.Version == 1 && parkName(e.RunID) && (e.Placement == "pool" || e.Placement == "adhoc") &&
		e.Attempt > 0 && parkName(e.Generation) && parkName(e.ExecutionID) && parkDigest(e.DefinitionSHA256) &&
		(e.Mode == ExecutionLegacy || e.Mode == ExecutionStaged) && validResultObjectID(e.BaseCommit) && parkDigest(e.CommonSHA256)
}

// ParseParkEvidence accepts only the bounded canonical form emitted at preparation.
func ParseParkEvidence(value string) (ParkEvidence, error) {
	var e ParkEvidence
	if len(value) <= 8192 && json.Unmarshal([]byte(value), &e) == nil && e.Valid() {
		if encoded, _ := json.Marshal(e); string(encoded) == value {
			return e, nil
		}
	}
	return ParkEvidence{}, ErrContinuityBindingMismatch
}

func (f *RunFinalizer) capturePark(ctx context.Context, frozen Finalization, evidence workspaceResultEvidence) {
	l := f.config.Lease
	event := frozen.Payload.Event
	if !l.CapturePark || l.Workflow == nil || l.Workflow.ProcessYAML == "" || ValidateRunBindingForLease(l) != nil ||
		!parkName(l.TaskID) || event.TaskID != l.TaskID || event.Reason != EscalationReasonHumanReviewRequest ||
		strings.TrimSpace(event.Question) == "" || !parkName(event.Metadata["origin_stage"]) || !parkName(event.Metadata["workflow_state"]) ||
		frozen.InspectionRequired || frozen.RetainCheckpoint || frozen.Diagnostic != nil || event.Dehydration != nil ||
		!evidence.candidateObserved || evidence.candidateDirty || evidence.observationError != "" {
		return
	}
	if session := RunEventSessionFromContext(ctx); session != nil && session.CheckWorkflowEffects() != nil {
		return
	}
	f.mu.Lock()
	ws := f.workspace
	f.mu.Unlock()
	if ws == nil || ws.ManagedIdentity == nil {
		return
	}
	id, ref := ws.ManagedIdentity, evidence.candidate
	if !id.localLeaseBranch || id.RunID != l.Run.RunID || id.Lease != l.Run.Lease || ref == nil ||
		id.RepositoryCommonDir != ref.RepositoryCommonDir || id.Branch != ref.Branch || id.BaseCommit != ref.BaseCommit || !ValidParkResult(*ref) {
		return
	}
	// Execution admission already checked the frozen definition and version.
	mode := ExecutionLegacy
	if l.Contract.StagedVersion() {
		mode = ExecutionStaged
	} else if l.Contract.HasExecutionSettings() {
		return
	}
	e := ParkEvidence{Version: 1, RunID: l.Run.RunID, Placement: l.Run.Placement, Attempt: l.Run.Attempt, Generation: l.LeaseGeneration, ExecutionID: l.ExecutionID, DefinitionSHA256: parkHash(l.Workflow.ProcessYAML), Mode: mode, BaseCommit: id.BaseCommit, CommonSHA256: parkHash(id.RepositoryCommonDir)}
	if e.Valid() {
		if raw, err := json.Marshal(e); err == nil && len(raw) <= 8192 {
			event.Metadata[ParkEvidenceKey] = string(raw)
		}
	}
}

// ValidParkResult checks syntax only. No path supplied by a peer selects a repository.
func ValidParkResult(ref WorkspaceResultRef) bool {
	dir := ref.RepositoryCommonDir
	return len(dir) <= 4096 && filepath.IsAbs(dir) && filepath.Clean(dir) == dir && !strings.ContainsRune(dir, 0) &&
		ValidParkBranch(ref.Branch, ref.BaseCommit, ref.HeadCommit)
}

// ValidParkBranch validates the closed managed branch namespace and object IDs.
func ValidParkBranch(branch, base, head string) bool {
	const prefix = "refs/heads/weft/lease/"
	return strings.HasPrefix(branch, prefix) && validManagedWorkspaceID(strings.TrimPrefix(branch, prefix)) &&
		validResultObjectID(base) && validResultObjectID(head) && len(base) == len(head)
}

// ManagedStartProvisioner derives a fresh factory before lease scoping.
type ManagedStartProvisioner interface {
	LeaseWorkspaceProvisioner
	WithManagedStart(WorkspaceResultRef) (LeaseWorkspaceProvisioner, error)
}

func (p *managedWorktreeProvisioner) WithManagedStart(ref WorkspaceResultRef) (LeaseWorkspaceProvisioner, error) {
	if p.fleet != nil || p.lease != nil || p.startCommit != "" || p.startResult != nil || !ValidParkResult(ref) {
		return nil, &WorkspaceResultRecoveryError{Err: errors.New("parked start requires an unbound local managed factory and complete result")}
	}
	next, err := NewManagedWorktreeProvisioner(ManagedWorktreeConfig{PrivateStore: p.privateStore, BaseDir: p.baseDir, SourceRoot: p.sourceRoot, StartCommit: ref.HeadCommit, StartResult: &ref})
	if err != nil {
		return nil, err
	}
	return next.(*managedWorktreeProvisioner), nil
}

const (
	ParkLegacy     = "legacy"
	ParkContext    = "context"
	ParkProvenance = "provenance"
)

// ParkedStart is an authenticated successor instruction, never a range certificate.
type ParkedStart struct {
	SourceRunID         string             `json:"source_run_id"`
	TargetRunID         string             `json:"target_run_id"`
	TaskID              string             `json:"task_id"`
	DecisionID          string             `json:"decision_id"`
	DecisionType        string             `json:"decision_type"`
	Cursor              string             `json:"cursor"`
	Origin              string             `json:"origin"`
	DefinitionSHA256    string             `json:"definition_sha256"`
	AuthorizationDigest string             `json:"authorization_digest"`
	Result              WorkspaceResultRef `json:"result"`
	Transfer            string             `json:"transfer"`
	SourceRevision      uint64             `json:"source_revision,omitempty"`
	SourceAuthor        string             `json:"source_author,omitempty"`
}

func (p ParkedStart) Validate(l TaskLease) error {
	if !l.CapturePark || ValidateRunBindingForLease(l) != nil || !parkName(l.ExecutionID) || !parkName(p.SourceRunID) ||
		p.SourceRunID != l.Run.PredecessorRunID || p.TargetRunID != l.Run.RunID || p.SourceRunID == p.TargetRunID ||
		!parkName(p.TaskID) || p.TaskID != l.TaskID || !parkName(p.Cursor) || !parkName(p.Origin) ||
		l.Workflow == nil || l.Workflow.ProcessYAML == "" || l.Workflow.StartState != p.Cursor ||
		parkHash(l.Workflow.ProcessYAML) != p.DefinitionSHA256 || !parkDigest(p.AuthorizationDigest) || !ValidParkResult(p.Result) ||
		len(l.ResumeDecisions) != 1 || !parkName(p.DecisionID) || !parkName(p.DecisionType) {
		return ErrContinuityBindingMismatch
	}
	d := l.ResumeDecisions[0]
	if d.ID != p.DecisionID || d.DecisionType != p.DecisionType || strings.TrimSpace(d.Question) == "" || strings.TrimSpace(d.Answer) == "" {
		return ErrContinuityBindingMismatch
	}
	def, err := l.Workflow.EffectiveDefinition()
	if err != nil {
		return err
	}
	if _, ok := def.States[p.Cursor]; !ok || !def.WorkStates()[p.Origin] || l.Workflow.ProcessName != "" && l.Workflow.ProcessName != def.Name {
		return ErrContinuityBindingMismatch
	}
	mode, err := ExecutionModeForPlacement(l.Run.Placement, def, l.Contract, p.Cursor, l.Workflow.TargetState)
	if err != nil {
		return err
	}
	if mode == ExecutionLegacy && p.Transfer == ParkLegacy && p.SourceRevision == 0 && p.SourceAuthor == "" {
		return nil
	}
	if mode == ExecutionStaged && (p.Transfer == ParkContext || p.Transfer == ParkProvenance) && p.SourceRevision > 0 && parkName(p.SourceAuthor) {
		return nil
	}
	return ErrContinuityBindingMismatch
}

// CheckWorkspace checks both retained source and fresh checkout immediately
// before handoff. A matching allocation record alone cannot prove current HEAD.
func (p ParkedStart) CheckWorkspace(ctx context.Context, ws *Workspace, lease LeaseRef) error {
	source := ws.RootDir
	if ws.ManagedIdentity != nil && ws.ManagedIdentity.privateStore {
		source = ws.RepoURL
		ctx = context.WithValue(ctx, privateGitKey{}, true)
	}
	if err := ValidateManagedStartResult(ctx, source, &p.Result); err != nil {
		return err
	}
	observed, err := inspectManagedWorkspace(ctx, ws, lease, inspectResultForUse)
	if err != nil {
		return &WorkspaceResultRecoveryError{RootDir: ws.RootDir, Err: err}
	}
	if observed.Dirty || observed.Result == nil || observed.Result.HeadCommit != p.Result.HeadCommit {
		return &WorkspaceResultRecoveryError{RootDir: ws.RootDir, Err: errors.New("parked successor no longer clean at the admitted head")}
	}
	return nil
}

// ImportRequest derives target facts solely from the authenticated store context.
func (p ParkedStart) ImportRequest(c RunStateContext) (ImportRequest, error) {
	if p.Transfer != ParkContext && p.Transfer != ParkProvenance || c.Run.RunID != p.TargetRunID || c.Run.PredecessorRunID != p.SourceRunID ||
		c.Subject.TaskRef != p.TaskID || c.Subject.Owner == "" || c.Subject.Store == "" || c.ScopeID == "" || c.AuthorRef == "" ||
		c.Workflow.SHA256 != p.DefinitionSHA256 || (p.Transfer == ParkContext && p.SourceAuthor != c.AuthorRef) {
		return ImportRequest{}, ErrContinuityBindingMismatch
	}
	raw, _ := json.Marshal(p.Result)
	return ImportRequest{SourceRunID: p.SourceRunID, SourceRevision: p.SourceRevision, TargetRunID: p.TargetRunID,
		Scope: ScopeTask{ScopeID: c.ScopeID, Subject: c.Subject}, AuthorRef: c.AuthorRef, Workflow: c.Workflow,
		Result: RunStateArtifact{Reference: p.Result.Branch, Digest: parkHash(string(raw)), Content: string(raw)}, HandoffReceipt: p.AuthorizationDigest}, nil
}
