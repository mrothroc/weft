package executor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
)

var (
	ErrRunStateNotFound             = errors.New("run-state record not found")
	ErrContinuityBindingMismatch    = errors.New("CONTINUITY_BINDING_MISMATCH")
	ErrContinuityHandoffUnavailable = errors.New("CONTINUITY_HANDOFF_UNAVAILABLE")
)

type RunStateSubject struct{ Owner, Store, TaskRef string }
type RunStateWorkflow struct{ Name, Version, SHA256 string }
type ScopeTask struct {
	ScopeID string
	Subject RunStateSubject
}

// RunStateContext is supplied by trusted composition. Run contains private
// acquisition material and must never be serialized into records or events.
type RunStateContext struct {
	ScopeID     string
	Subject     RunStateSubject
	AuthorRef   string
	Workflow    RunStateWorkflow
	ExecutionID string
	Run         RunBinding `json:"-"`

	// SessionDirectory is a trusted retained locator, outside the workspace.
	SessionDirectory string `json:"-"`
}

// Equal compares contexts with Run by identity (RunBinding.Equal); == would
// also compare DispatchedAt's monotonic reading and Location.
func (c RunStateContext) Equal(o RunStateContext) bool {
	return c.ScopeID == o.ScopeID && c.Subject == o.Subject && c.AuthorRef == o.AuthorRef && c.Workflow == o.Workflow && c.ExecutionID == o.ExecutionID && c.Run.Equal(o.Run) && c.SessionDirectory == o.SessionDirectory
}

type AffinitySession struct {
	Engine           string `json:"engine"`
	SessionID        string `json:"session_id"`
	Model            string `json:"model,omitempty"`
	AdapterVersion   string `json:"adapter_version,omitempty"`
	Locator          string `json:"locator,omitempty"`
	Digest           string `json:"digest,omitempty"`
	Principal        string `json:"principal,omitempty"`
	PortabilityScope string `json:"portability_scope,omitempty"`
	SettingsDigest   string `json:"settings_digest,omitempty"`
}
type RunStateArtifact struct {
	Reference, Digest string
	Content           string `json:"content,omitempty"`
}

const RunStateTerminationReasonLimit = 512

// RunStateTermination records interrupted execution during terminal preparation,
// not confirmation that a terminal provider accepted the outcome.
type RunStateTermination struct {
	EngineExit       string             `json:"engine_exit,omitempty"`
	Message          string             `json:"message,omitempty"`
	MessageTruncated bool               `json:"message_truncated,omitempty"`
	Kind             TerminalReportKind `json:"kind"`
	Reason           string             `json:"reason"`
}

// VisitInput records the verified input separately from the stage's output.
type VisitInput struct {
	StoredRef string `json:"stored_ref,omitempty"`
	Revision  string `json:"revision,omitempty"`
	Receipt   string `json:"receipt"`
}
type RunStateVisit struct {
	Input                     *VisitInput          `json:"input,omitempty"`
	Termination               *RunStateTermination `json:"termination,omitempty"`
	Adapter                   string               `json:"adapter,omitempty"`
	LaunchNonce               string               `json:"launch_nonce,omitempty"`
	ActorRef                  string               `json:"actor_ref,omitempty"`
	SelectedEngine            string               `json:"selected_engine,omitempty"`
	IndependentOf             string               `json:"independent_of,omitempty"`
	ArtifactDeclarationDigest string               `json:"artifact_declaration_digest,omitempty"`
	Mode                      string               `json:"mode,omitempty"`
	Number                    uint64               `json:"number"`
	Stage                     string               `json:"stage"`
	Anchor                    string               `json:"anchor,omitempty"`
	Status                    string               `json:"status"`
	Session                   AffinitySession      `json:"session"`
	Output                    RunStateArtifact     `json:"output"`
	Attempt                   uint64               `json:"attempt"`
	Generation                string               `json:"generation"`
	ExecutionID               string               `json:"execution_id"`
	GrantFingerprint          string               `json:"grant_fingerprint"`
}

// ImportedOutput retains an artifact's original run and visit identity.
type ImportedOutput struct {
	SourceRunID, State string
	Visit              uint64
	Artifact           RunStateArtifact
}

// RecoveredStage pins the interrupted input independently of the native session.
type RecoveredStage struct {
	Stage, StoredRef, Revision string
}

// RunState is retained independently of checkpoints and workspaces. An
// in-flight/unknown visit is inspection evidence, never permission to replay.
type RunState struct {
	Recovery          *RecoveredStage            `json:"recovery,omitempty"`
	ImportedOutputs   []ImportedOutput           `json:"imported_outputs,omitempty"`
	SchemaVersion     int                        `json:"schema_version"`
	RunID             string                     `json:"run_id"`
	Revision          uint64                     `json:"revision"`
	Context           RunStateContext            `json:"context"`
	AffinitySessions  map[string]AffinitySession `json:"affinity_sessions"`
	StageVisits       []RunStateVisit            `json:"stage_visits"`
	ImportedFrom      string                     `json:"imported_from,omitempty"`
	ImportedRevision  uint64                     `json:"imported_revision,omitempty"`
	ImportDigest      string                     `json:"import_digest,omitempty"`
	ReservedFor       string                     `json:"reserved_for,omitempty"`
	ReservationDigest string                     `json:"reservation_digest,omitempty"`
	// EngineProvenance is the run-level engine selection recorded at init for a
	// staged run; absent (nil) on records created without one.
	EngineProvenance *EngineProvenance `json:"engine_provenance,omitempty"`
	Result           RunStateArtifact  `json:"result"`
}

// Mutations append visits and observe/complete only the current open visit.
// Init creates an empty record; importing requires the separately certified seam.
type RunStateMutation struct {
	Input                     *VisitInput          `json:"input,omitempty"`
	Termination               *RunStateTermination `json:"termination,omitempty"`
	Adapter                   string               `json:"adapter,omitempty"`
	LaunchNonce               string               `json:"launch_nonce,omitempty"`
	ActorRef                  string               `json:"actor_ref,omitempty"`
	SelectedEngine            string               `json:"selected_engine,omitempty"`
	IndependentOf             string               `json:"independent_of,omitempty"`
	ArtifactDeclarationDigest string               `json:"artifact_declaration_digest,omitempty"`
	Mode                      string               `json:"mode,omitempty"`
	Kind                      string               `json:"kind"`
	Stage                     string               `json:"stage,omitempty"`
	Anchor                    string               `json:"anchor,omitempty"`
	Visit                     uint64               `json:"visit,omitempty"`
	Session                   AffinitySession      `json:"session"`
	Output                    RunStateArtifact     `json:"output"`
}
type RunStateReceipt struct {
	RunID    string
	Revision uint64
	Digest   string
}

func RunStateMutationDigest(revision uint64, mutation RunStateMutation) string {
	data, _ := json.Marshal(struct {
		Revision uint64
		Mutation RunStateMutation
	}{revision, mutation})
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

// RunStateStore is placement neutral. Implementations capture immutable scope,
// subject, author, workflow and acquisition; identifiers alone confer no access.
type RunStateStore interface {
	ExecutionContext(context.Context) (RunStateContext, error)
	Load(context.Context, string) (RunState, error)
	Apply(context.Context, uint64, RunStateMutation) (RunStateReceipt, error)
	Lookup(context.Context, ScopeTask) ([]RunState, error)
	Import(context.Context, ImportRequest) (RunStateReceipt, error)
}

type ImportRequest struct {
	SourceRunID    string
	SourceRevision uint64
	TargetRunID    string
	Scope          ScopeTask
	AuthorRef      string
	Workflow       RunStateWorkflow
	Result         RunStateArtifact
	HandoffReceipt string
}
type VerifiedHandoff struct {
	SourceRunID    string
	SourceRevision uint64
	RangeCompleted bool
	Target         ScopeTask
	AuthorRef      string
	Workflow       RunStateWorkflow
	Result         RunStateArtifact
}
type HandoffVerifier interface {
	Verify(context.Context, ImportRequest) (VerifiedHandoff, error)
}
type HandoffVerifierFunc func(context.Context, ImportRequest) (VerifiedHandoff, error)

func (f HandoffVerifierFunc) Verify(ctx context.Context, r ImportRequest) (VerifiedHandoff, error) {
	return f(ctx, r)
}

// RunStateOperation is private admission data, not public event payload.
type RunStateOperation struct {
	Binding RunBinding
	Context RunStateContext
	Digest  string
}

// RunStateCommit acquires the store writer, calls the fresh read-only predicate,
// then performs and commits the mutation while the authority fence remains held.
type RunStateCommit func(context.Context, func(context.Context) error) error

// MutationAuthority validates captured identity/digest, spans physical commit and
// confirms the exact receipt. A future placement supplies its authentic authority
// predicate and transaction hook; separate commits require uncertainty handling.
type MutationAuthority interface {
	Mutate(context.Context, RunStateOperation, RunStateCommit) error
}
type MutationAuthorityFunc func(context.Context, RunStateOperation, RunStateCommit) error

func (f MutationAuthorityFunc) Mutate(ctx context.Context, op RunStateOperation, commit RunStateCommit) error {
	return f(ctx, op, commit)
}

// RunStateRecoveryError stops dependent work and retains evidence. It never
// authorizes engine replay, fallback terminal reporting or workspace cleanup.
type RunStateRecoveryError struct{ Err error }

func (e *RunStateRecoveryError) Error() string {
	return "run-state persistence unconfirmed: " + e.Err.Error()
}
func (e *RunStateRecoveryError) Unwrap() error { return e.Err }

// RunStateImportDigest binds the exact certified source and target request.
func RunStateImportDigest(request ImportRequest) string {
	data, _ := json.Marshal(request)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// FreshProcessMode identifies an independent launch with no native session.
const FreshProcessMode = "fresh_process"
const FreshProcessAdapter = "claude"

// ValidFreshEngines restricts process evidence to the supported ad hoc recipe.
func ValidFreshEngines(placement, adapter, selected, anchor string) bool {
	return placement == "adhoc" && adapter == FreshProcessAdapter && anchor != "" && selected != "" && selected != anchor
}

// ValidLaunchNonce checks the encoding used by the process observer.
func ValidLaunchNonce(n string) bool { return canonicalLowerUUID(n) }

// ValidFreshVisit checks the bound head and excludes evidence from earlier visits.
func (s RunState) ValidFreshVisit(v RunStateVisit, placement string) bool {
	a, ok := s.AffinitySessions[v.IndependentOf]
	if !ok || v.Mode != FreshProcessMode || v.IndependentOf == "" || v.Anchor != "" ||
		v.Session != (AffinitySession{}) || a.SessionID == "" || a.Principal == "" || a.Principal != s.Context.AuthorRef ||
		v.ActorRef == "" || v.ActorRef == a.Principal || !ValidFreshEngines(placement, v.Adapter, v.SelectedEngine, a.Engine) {
		return false
	}
	if v.Number == 0 || v.Number > uint64(len(s.StageVisits))+1 {
		return false
	}
	for _, prior := range s.StageVisits[:v.Number-1] {
		if prior.ActorRef == v.ActorRef || (v.LaunchNonce != "" && prior.LaunchNonce == v.LaunchNonce) {
			return false
		}
	}
	return true
}
