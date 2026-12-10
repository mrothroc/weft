package daemonproto

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"

	"wefthq.dev/weft/core/jsonstrict"
	"wefthq.dev/weft/core/plugin/transport"
)

const (
	ComponentGitHost        = "git_host"
	CapabilityGitLandV1     = "git-host:land-v1"
	MethodGitLandReadTarget = "read_target"
	MethodGitLandPrepare    = "prepare"
	MethodGitLandApply      = "apply"
	MethodGitLandRelease    = "release"
)

type GitLandScope struct {
	Project    string `json:"project"`
	Repository string `json:"repository"`
	TargetRef  string `json:"target_ref"`
}

type GitLandSource struct {
	Repository string `json:"repository"`
	Ref        string `json:"ref"`
	BaseOID    string `json:"base_oid"`
	HeadOID    string `json:"head_oid"`
}

type GitLandReadTargetRequest struct {
	Scope       GitLandScope `json:"scope"`
	OperationID string       `json:"operation_id,omitempty"`
}

type GitLandReadTargetResponse struct {
	Scope            GitLandScope          `json:"scope"`
	CommitOID        string                `json:"commit_oid"`
	TreeOID          string                `json:"tree_oid"`
	OperationReceipt *GitLandApplyResponse `json:"operation_receipt,omitempty"`
}

type GitLandPrepareRequest struct {
	Scope             GitLandScope  `json:"scope"`
	OperationID       string        `json:"operation_id"`
	Source            GitLandSource `json:"source"`
	ExpectedTargetOID string        `json:"expected_target_oid"`
}

type GitLandPrepareResponse struct {
	GitLandPrepareRequest
	CandidateOID     string `json:"candidate_oid"`
	CandidateTreeOID string `json:"candidate_tree_oid"`
	WorkspaceHandle  string `json:"workspace_handle"`
	VerificationRoot string `json:"verification_root,omitempty"`
}

type GitLandApplyRequest struct {
	GitLandPrepareRequest
	CandidateOID    string `json:"candidate_oid"`
	VerifiedTreeOID string `json:"verified_tree_oid"`
	WorkspaceHandle string `json:"workspace_handle"`
}

type GitLandApplyResponse struct {
	Scope            GitLandScope `json:"scope"`
	OperationID      string       `json:"operation_id"`
	OldTargetOID     string       `json:"old_target_oid"`
	AppliedCommitOID string       `json:"applied_commit_oid"`
	ReceiptRef       string       `json:"receipt_ref"`
}

type GitLandReleaseRequest struct {
	Scope           GitLandScope `json:"scope"`
	OperationID     string       `json:"operation_id"`
	WorkspaceHandle string       `json:"workspace_handle,omitempty"`
}

type GitLandReleaseResponse struct {
	Scope       GitLandScope `json:"scope"`
	OperationID string       `json:"operation_id"`
	Disposition string       `json:"disposition"`
}

type GitLandReason string

const (
	GitLandSourceUnavailable  GitLandReason = "source-unavailable"
	GitLandSourceMoved        GitLandReason = "source-moved"
	GitLandTargetUnavailable  GitLandReason = "target-unavailable"
	GitLandTargetMoved        GitLandReason = "target-moved"
	GitLandUnsupportedHistory GitLandReason = "unsupported-history"
	GitLandRebaseConflict     GitLandReason = "rebase-conflict"
	GitLandAlreadyOnTarget    GitLandReason = "already-on-target"
	GitLandEmptyRebase        GitLandReason = "empty-rebase"
	GitLandFailed             GitLandReason = "git-failed"
	GitLandWriteUnconfirmed   GitLandReason = "write-unconfirmed"
	GitLandCleanupUnconfirmed GitLandReason = "cleanup-unconfirmed"
	GitLandCandidateChanged   GitLandReason = "candidate-changed"
)

// GitLandErrorReason recognizes the public reasons while preserving the
// transport error category independently.
func GitLandErrorReason(err *transport.ProtocolError) (GitLandReason, bool) {
	if err == nil {
		return "", false
	}
	value, _ := err.Details["error_kind"].(string)
	switch reason := GitLandReason(value); reason {
	case GitLandSourceUnavailable, GitLandSourceMoved, GitLandTargetUnavailable, GitLandTargetMoved,
		GitLandUnsupportedHistory, GitLandRebaseConflict, GitLandAlreadyOnTarget, GitLandEmptyRebase,
		GitLandFailed, GitLandWriteUnconfirmed, GitLandCleanupUnconfirmed, GitLandCandidateChanged:
		return reason, true
	default:
		return "", false
	}
}

var gitLandID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
var gitLandOID = regexp.MustCompile(`^(?:[a-f0-9]{40}|[a-f0-9]{64})$`)

func gitLandText(s string) bool {
	return len(s) > 0 && len(s) <= 4096 && strings.TrimSpace(s) == s && strings.IndexFunc(s, unicode.IsControl) < 0
}

func gitLandRef(ref string) bool {
	return gitLandText(ref) && strings.HasPrefix(ref, "refs/heads/") && len(ref) > len("refs/heads/") &&
		!strings.ContainsAny(ref, " ~^:?*[\\") && !strings.Contains(ref, "..") && !strings.Contains(ref, "@{")
}

func (s GitLandScope) valid() bool {
	return gitLandText(s.Project) && gitLandText(s.Repository) && gitLandRef(s.TargetRef)
}

func (p GitLandPrepareRequest) valid() bool {
	return p.Scope.valid() && gitLandID.MatchString(p.OperationID) && gitLandText(p.Source.Repository) &&
		gitLandRef(p.Source.Ref) && gitLandOID.MatchString(p.Source.BaseOID) && gitLandOID.MatchString(p.Source.HeadOID) &&
		gitLandOID.MatchString(p.ExpectedTargetOID)
}

func decodeGitLand[T any](raw json.RawMessage, validate func(T) bool, code string) (T, error) {
	var p T
	if err := jsonstrict.Decode(raw, &p); err != nil || !validate(p) {
		var zero T
		return zero, Error(code, "invalid git land payload")
	}
	return p, nil
}

func DecodeGitLandReadTargetRequest(raw json.RawMessage) (GitLandReadTargetRequest, error) {
	return decodeGitLand(raw, func(p GitLandReadTargetRequest) bool {
		return p.Scope.valid() && (p.OperationID == "" || gitLandID.MatchString(p.OperationID))
	}, CodeInvalidParams)
}

func DecodeGitLandPrepareRequest(raw json.RawMessage) (GitLandPrepareRequest, error) {
	return decodeGitLand(raw, GitLandPrepareRequest.valid, CodeInvalidParams)
}

func DecodeGitLandApplyRequest(raw json.RawMessage) (GitLandApplyRequest, error) {
	return decodeGitLand(raw, func(p GitLandApplyRequest) bool {
		return p.valid() && gitLandOID.MatchString(p.CandidateOID) &&
			gitLandOID.MatchString(p.VerifiedTreeOID) && gitLandID.MatchString(p.WorkspaceHandle)
	}, CodeInvalidParams)
}

func DecodeGitLandReleaseRequest(raw json.RawMessage) (GitLandReleaseRequest, error) {
	return decodeGitLand(raw, func(p GitLandReleaseRequest) bool {
		return p.Scope.valid() && gitLandID.MatchString(p.OperationID) &&
			(p.WorkspaceHandle == "" || gitLandID.MatchString(p.WorkspaceHandle))
	}, CodeInvalidParams)
}

func (r GitLandApplyResponse) matches(scope GitLandScope, operationID string) bool {
	return r.Scope == scope && r.OperationID == operationID && gitLandOID.MatchString(r.OldTargetOID) &&
		gitLandOID.MatchString(r.AppliedCommitOID) && r.OldTargetOID != r.AppliedCommitOID && gitLandText(r.ReceiptRef)
}

func DecodeGitLandReadTargetResponse(raw json.RawMessage, p GitLandReadTargetRequest) (GitLandReadTargetResponse, error) {
	return decodeGitLand(raw, func(r GitLandReadTargetResponse) bool {
		return r.Scope == p.Scope && gitLandOID.MatchString(r.CommitOID) && gitLandOID.MatchString(r.TreeOID) &&
			(r.OperationReceipt == nil || p.OperationID != "" && r.OperationReceipt.matches(p.Scope, p.OperationID))
	}, "INVALID_RESULT")
}

func DecodeGitLandPrepareResponse(raw json.RawMessage, p GitLandPrepareRequest) (GitLandPrepareResponse, error) {
	return decodeGitLand(raw, func(r GitLandPrepareResponse) bool {
		return r.GitLandPrepareRequest == p && gitLandOID.MatchString(r.CandidateOID) && r.CandidateOID != p.ExpectedTargetOID &&
			gitLandOID.MatchString(r.CandidateTreeOID) && gitLandID.MatchString(r.WorkspaceHandle) &&
			(r.VerificationRoot == "" || gitLandText(r.VerificationRoot) && filepath.IsAbs(r.VerificationRoot) &&
				filepath.Clean(r.VerificationRoot) == r.VerificationRoot)
	}, "INVALID_RESULT")
}

func DecodeGitLandApplyResponse(raw json.RawMessage, p GitLandApplyRequest) (GitLandApplyResponse, error) {
	return decodeGitLand(raw, func(r GitLandApplyResponse) bool {
		return r.matches(p.Scope, p.OperationID) && r.OldTargetOID == p.ExpectedTargetOID
	}, "INVALID_RESULT")
}

func DecodeGitLandReleaseResponse(raw json.RawMessage, p GitLandReleaseRequest) (GitLandReleaseResponse, error) {
	return decodeGitLand(raw, func(r GitLandReleaseResponse) bool {
		return r.Scope == p.Scope && r.OperationID == p.OperationID &&
			(r.Disposition == "removed" || r.Disposition == "already_removed")
	}, "INVALID_RESULT")
}
