// Package evidence is the canonical home for the completion-evidence
// contracts a C2-connected worker reports against. These types describe
// cloud-sandbox (patch) and persistent-project (VCS-mutation) completion
// evidence — C2-adapter vocabulary, not generic process-runner contracts.
//
// It lives in the root module's pkg/c2 adapter tree, OUTSIDE the core
// module, precisely BECAUSE it is C2-adapter vocabulary: the core module
// (wefthq.dev/weft/core) owns no C2/GCS/Cloud-Run/patch-policy concepts, so
// the generic worker runtime depends only on neutral contracts. The package
// is dependency-clean (stdlib only) so the cross-repo C2 server can vendor
// just this package as the shared, published completion-evidence contract,
// the same way storage plugins vendor pkg/syncinterchange.
//
// Note on module direction: a backward-compat alias inside the core module
// is structurally impossible — the root module depends on core, so core
// cannot import this root-module package without a circular module
// dependency. The move out of core is therefore necessarily clean; nothing
// in the host repo imports these contracts.
//
//   - PatchEvidenceReporter is the cloud-sandbox path. An EphemeralSandbox
//     worker reports completion by uploading a patch tarball to GCS via a
//     signed URL and attesting the upload with a WorkerCredential. The
//     C2 server enforces patch_policy on this channel — required-policy
//     tasks must produce a patch_uri or fail.
//
//   - VCSMutationReporter is the persistent-project path. A
//     PersistentProject worker (typically the developer's own checkout)
//     mutates its existing git worktree in place and reports completion
//     as a (branch, commit_sha, status) triple. There is no tarball;
//     trust comes from the daemon already owning the worktree the human
//     is working in.
//
// Both interfaces are deliberately narrow: they describe just enough
// evidence for the C2 server to persist + expose, not the entire execution
// result. Other completion data (gate results, metrics, duration) flows
// through the generic executor RunResult unchanged.
//
// The wire format for VCS-mutation evidence is fixed
// (CompletionPayload{kind=vcs_mutation, branch, commit_sha, status});
// VCSMutationReporter is the SERVER-SIDE deserialization shape, not a new
// wire envelope. Any change here must keep the JSON tags compatible with the
// CompletionPayload envelope.
//
// SHIP-TOGETHER: this package moved from wefthq.dev/weft/core/c2evidence to
// wefthq.dev/weft/pkg/c2/evidence as part of the OSS core-neutrality work.
// The cross-repo C2 server must switch its import to this path (and the
// package qualifier from c2evidence. to evidence.); the exported symbols,
// enum string values, and JSON tags are unchanged, so the cutover is import-
// path only.
package evidence

// PatchEvidenceReporter is the completion evidence contract for
// EphemeralSandbox workers (cloud-worker Cloud Run Jobs). Implementations
// describe a patch artifact uploaded to a signed-URL endpoint plus the
// attestation that proves the worker was the one that uploaded it.
//
// FilesChanged may be zero for empty-diff success outcomes; use Status
// to disambiguate.
type PatchEvidenceReporter interface {
	// PatchURI is the signed-URL or canonical URI of the uploaded patch
	// tarball. Empty when the patch was empty (Status == empty) or upload
	// failed (Status == upload_failed).
	PatchURI() string

	// BaselineSHA is the synthetic baseline ref the sandbox built against
	// (typically the commit recorded at workspace provisioning). The C2
	// server uses this to anchor the patch when materializing it back
	// into a real branch.
	BaselineSHA() string

	// WorkerCredential is the attestation token issued to the cloud
	// worker. It binds the patch to the specific Cloud Run Job that
	// produced it.
	WorkerCredential() string

	// FilesChanged is the count of files in the diff. Zero is valid for
	// empty-patch success outcomes.
	FilesChanged() int

	// Status describes whether the patch was uploaded, deliberately
	// empty, or failed to upload. Maps 1:1 to the C2-side
	// PatchOutcome enum.
	Status() PatchEvidenceStatus
}

// VCSMutationReporter is the completion evidence contract for
// PersistentProject workers. Implementations describe a branch + commit
// the worker pushed (or attempted to push) into the long-lived worktree
// the daemon owns.
//
// CommitSHA may be empty when Status reports a non-success outcome
// (e.g. merge_conflict before any commit was made).
type VCSMutationReporter interface {
	// Branch is the branch name the worker committed to (e.g.
	// "feat/<task_id>"). Always non-empty for a real completion.
	Branch() string

	// CommitSHA is the HEAD sha after the worker's commits. Empty when
	// no commit was produced (Status != success / no_diff).
	CommitSHA() string

	// Status describes the outcome of the worktree mutation. The C2
	// server persists this verbatim and surfaces it on
	// TaskStatusResponse.
	Status() VCSMutationStatus

	// FilesChanged is the count of files in the worker's commits. Zero
	// is valid for no_diff outcomes.
	FilesChanged() int
}

// PatchEvidenceStatus is the canonical enum for PatchEvidenceReporter.Status().
// Values mirror the C2 patch_outcome wire vocabulary so server-side
// translation is a no-op.
type PatchEvidenceStatus string

const (
	// PatchEvidenceUploaded indicates the patch tarball was successfully
	// uploaded to GCS and PatchURI() points at it.
	PatchEvidenceUploaded PatchEvidenceStatus = "patch_uploaded"

	// PatchEvidenceEmpty indicates a deliberately empty patch under a
	// permissive policy (explicit_empty_allowed). PatchURI() is empty.
	PatchEvidenceEmpty PatchEvidenceStatus = "patch_empty"

	// PatchEvidenceUploadFailed indicates the worker tried to upload but
	// the PUT failed. The lease should be transitioned to terminal-fail
	// with PATCH_ARTIFACT_UPLOAD_FAILED.
	PatchEvidenceUploadFailed PatchEvidenceStatus = "patch_upload_failed"

	// PatchEvidenceMissingInvalid is the C2-side fallback when no patch
	// outcome was reported and one was required. Workers do not emit
	// this; the server derives it.
	PatchEvidenceMissingInvalid PatchEvidenceStatus = "patch_missing_invalid"
)

// Legacy bare patch-outcome literals. Before the CL2 vocabulary
// reconciliation, the cloud-worker emitted its patch-artifact evidence
// with these un-prefixed values inside the artifact JSON blob (the
// transient worker->C2 hop). They were never persisted — the C2 server
// always translated them to the canonical patch_* vocabulary above
// before writing the patch_outcome column — but in-flight artifact blobs
// from an older cloud-worker binary can still carry them. They are
// retained here solely so NormalizePatchEvidenceStatus can keep reading
// them; do NOT emit these for new evidence.
const (
	legacyPatchEvidenceUploaded     = "uploaded"
	legacyPatchEvidenceEmpty        = "empty"
	legacyPatchEvidenceUploadFailed = "upload_failed"
)

// NormalizePatchEvidenceStatus maps a raw patch-outcome string from a
// completion artifact blob to the canonical PatchEvidenceStatus,
// accepting BOTH the current patch_* vocabulary and the legacy bare
// vocabulary the cloud-worker emitted before the CL2 reconciliation.
//
// This is the single backward-compatibility boundary for the wire
// value: an older worker's "uploaded" and a newer worker's
// "patch_uploaded" both normalize to PatchEvidenceUploaded, so the
// server-derived (and therefore persisted) outcome is byte-identical
// regardless of which worker version produced the blob.
//
// The second return value reports whether the raw value was recognized.
// An unrecognized value normalizes to "" with ok=false so callers do
// not mis-promote an unknown outcome.
func NormalizePatchEvidenceStatus(raw string) (PatchEvidenceStatus, bool) {
	switch raw {
	case string(PatchEvidenceUploaded), legacyPatchEvidenceUploaded:
		return PatchEvidenceUploaded, true
	case string(PatchEvidenceEmpty), legacyPatchEvidenceEmpty:
		return PatchEvidenceEmpty, true
	case string(PatchEvidenceUploadFailed), legacyPatchEvidenceUploadFailed:
		return PatchEvidenceUploadFailed, true
	case string(PatchEvidenceMissingInvalid):
		return PatchEvidenceMissingInvalid, true
	default:
		return "", false
	}
}

// IsNegativePatchEvidenceStatus reports whether a raw patch-outcome
// string (in either the canonical or legacy vocabulary) is a negative
// terminal outcome — an explicit "no real patch" report. Negative
// outcomes are authoritative against any URI-derived "uploaded"
// inference: a contract-violating worker must not be able to fabricate
// uploaded evidence by pairing a stale URI with an admitted-empty or
// failed outcome. This is the security trust boundary the C2 server's
// patch-URI extraction relies on.
func IsNegativePatchEvidenceStatus(raw string) bool {
	switch raw {
	case string(PatchEvidenceEmpty), legacyPatchEvidenceEmpty,
		string(PatchEvidenceUploadFailed), legacyPatchEvidenceUploadFailed,
		string(PatchEvidenceMissingInvalid):
		return true
	default:
		return false
	}
}

// VCSMutationStatus is the canonical enum for VCSMutationReporter.Status().
// PersistentProject workers report exactly one of these per completion;
// the C2 server treats anything else as a contract violation.
type VCSMutationStatus string

const (
	// VCSMutationSuccess indicates the worker pushed at least one commit
	// to Branch and HEAD now points at CommitSHA.
	VCSMutationSuccess VCSMutationStatus = "success"

	// VCSMutationNoDiff indicates the worker decided the task required
	// no source changes (e.g. a design or investigation workflow). The
	// commit may be a no-op marker or absent.
	VCSMutationNoDiff VCSMutationStatus = "no_diff"

	// VCSMutationMergeConflict indicates the worker hit a conflict it
	// could not resolve. CommitSHA may be empty.
	VCSMutationMergeConflict VCSMutationStatus = "merge_conflict"

	// VCSMutationFailed indicates a non-conflict failure (e.g. push
	// rejected, hook failed). The lease should transition to fail.
	VCSMutationFailed VCSMutationStatus = "failed"
)

// PatchEvidence is the canonical concrete PatchEvidenceReporter. Cloud
// workers construct one of these after extracting the diff from the
// sandbox workspace. The exported fields are JSON-tagged so the C2
// server can deserialize a wire-level patch envelope directly into the
// struct without an intermediate adapter.
//
// Field names use the *Value suffix to avoid colliding with the
// interface methods of the same name (PatchURI, BaselineSHA, etc.).
type PatchEvidence struct {
	PatchURIValue         string              `json:"patch_uri,omitempty"`
	BaselineSHAValue      string              `json:"baseline_sha,omitempty"`
	WorkerCredentialValue string              `json:"worker_credential,omitempty"`
	FilesChangedValue     int                 `json:"files_changed"`
	StatusValue           PatchEvidenceStatus `json:"status,omitempty"`
}

// PatchURI implements PatchEvidenceReporter.
func (p PatchEvidence) PatchURI() string { return p.PatchURIValue }

// BaselineSHA implements PatchEvidenceReporter.
func (p PatchEvidence) BaselineSHA() string { return p.BaselineSHAValue }

// WorkerCredential implements PatchEvidenceReporter.
func (p PatchEvidence) WorkerCredential() string { return p.WorkerCredentialValue }

// FilesChanged implements PatchEvidenceReporter.
func (p PatchEvidence) FilesChanged() int { return p.FilesChangedValue }

// Status implements PatchEvidenceReporter.
func (p PatchEvidence) Status() PatchEvidenceStatus { return p.StatusValue }

// VCSMutation is the canonical concrete VCSMutationReporter. Persistent-
// project workers construct one of these after their commits land. The
// JSON tags are wire-compatible with the CompletionPayload envelope
// (kind=vcs_mutation, branch, commit_sha, status) and include
// files_changed so the C2 server can record the touch count on
// TaskStatusResponse without breaking older clients.
type VCSMutation struct {
	BranchValue       string            `json:"branch,omitempty"`
	CommitSHAValue    string            `json:"commit_sha,omitempty"`
	StatusValue       VCSMutationStatus `json:"status,omitempty"`
	FilesChangedValue int               `json:"files_changed"`
}

// Branch implements VCSMutationReporter.
func (v VCSMutation) Branch() string { return v.BranchValue }

// CommitSHA implements VCSMutationReporter.
func (v VCSMutation) CommitSHA() string { return v.CommitSHAValue }

// Status implements VCSMutationReporter.
func (v VCSMutation) Status() VCSMutationStatus { return v.StatusValue }

// FilesChanged implements VCSMutationReporter.
func (v VCSMutation) FilesChanged() int { return v.FilesChangedValue }

// Compile-time interface conformance assertions. Editing either type
// without updating its interface obligations should fail the build, not
// silently ship a broken contract.
var (
	_ PatchEvidenceReporter = PatchEvidence{}
	_ VCSMutationReporter   = VCSMutation{}
)
