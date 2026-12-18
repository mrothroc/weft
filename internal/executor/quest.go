package executor

import (
	"time"

	coreexec "wefthq.dev/weft/core/executor"
	"wefthq.dev/weft/core/knowledge"
)

// Quest is the complete execution context an executor receives.
type Quest struct {
	Task         TaskIdentity       `json:"task"`
	Process      ProcessState       `json:"process"`
	Context      ExecutionContext   `json:"context"`
	Verification []VerificationStep `json:"verification"`
	// RenderedSections are pre-rendered, domain-owned prompt blocks produced
	// by the active provider. Host prompt builders splice them verbatim
	// immediately after the description section and never parse their contents.
	RenderedSections []string                  `json:"rendered_sections,omitempty"`
	AgentGuide       string                    `json:"agent_guide,omitempty"`
	Revision         *RevisionInfo             `json:"revision,omitempty"`
	ResumeDecisions  []coreexec.ResumeDecision `json:"resume_decisions,omitempty"`

	// Limits carries the runner's own execution limits into the engine prompt:
	// the attempt deadline armed on the execution context and the lease-wide
	// revision rounds. It is json:"-" so a plugin-supplied task spec can neither
	// supply nor forge it; only host composition populates it, after decoding the
	// spec.
	Limits RunLimits `json:"-"`

	// Credentials carries sensitive material that adapters forward to the
	// spawned process via env vars. The struct is marked json:"-" so it is
	// never persisted to checkpoints, logged via the JSON marshaller, or
	// surfaced in any Quest dump. Each adapter must opt-in to using
	// fields here at exec.Command time.
	Credentials Credentials `json:"-"`
}

// RunLimits is the runner's own view of the limits an engine attempt runs
// under. It is prompt data, not instructions that change scope, and it is never
// serialized.
type RunLimits struct {
	// Deadline is the absolute deadline the runner armed for this attempt, taken
	// from the execution context. The zero value means the attempt is uncapped.
	Deadline time.Time
	// RevisionUsed and RevisionLimit are the lease-wide revision rounds already
	// consumed and the effective allowed limit.
	RevisionUsed  int
	RevisionLimit int
	// StageMayCapRevisions reports that this is a workflow lease, whose active
	// stage may declare its own max_revision_rounds below the lease-wide budget.
	// The executing stage is not visible to composition, so the rendered count is
	// qualified rather than recounted. Only host composition populates it.
	StageMayCapRevisions bool
}

// Credentials carries sensitive task-scoped material plumbed from the
// TaskLease (or other authenticated source) into the executor adapter.
// Fields here MUST never be JSON-serialized — the parent struct embeds
// this with json:"-" to enforce that at the marshaller level.
type Credentials struct {
	// TaskToken is the delegated, task-scoped JWT copied from the TaskLease.
	// Adapters forward it to the spawned process as WEFT_TASK_TOKEN.
	TaskToken string
}

// RevisionInfo carries gate feedback from a rejected attempt. When present,
// the executor is being re-run and should focus on fixing the listed findings.
// This is the structured replacement for the text-based preamble approach.
type RevisionInfo struct {
	Instructions       string                   `json:"instructions,omitempty"`
	Source             *coreexec.ArtifactInput  `json:"source,omitempty"`
	Inputs             []coreexec.ArtifactInput `json:"inputs,omitempty"`
	Attempt            int                      `json:"attempt"`
	GateName           string                   `json:"gate_name"`
	Findings           []GateFinding            `json:"findings"`
	PriorOutputSummary string                   `json:"prior_output_summary,omitempty"`
}

// GateFinding is a single gate violation surfaced to the executor.
type GateFinding struct {
	FindingRef     string `json:"finding_ref,omitempty"`
	Recommendation string `json:"recommendation,omitempty"`
	Severity       string `json:"severity"`
	Message        string `json:"message"`
	Category       string `json:"category,omitempty"`
	File           string `json:"file,omitempty"`
	Line           int    `json:"line,omitempty"`
}

// TaskIdentity contains the neutral task fields.
type TaskIdentity struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Priority    string `json:"priority"`
}

// ProcessState describes where the task is in the lifecycle state machine.
type ProcessState struct {
	CurrentState         string            `json:"current_state"`
	AvailableTransitions []string          `json:"available_transitions"`
	GateRequirements     []GateRequirement `json:"gate_requirements"`
}

// GateRequirement describes a gate that must pass for a specific transition.
type GateRequirement struct {
	TransitionFrom string `json:"transition_from"`
	TransitionTo   string `json:"transition_to"`
	GateType       string `json:"gate_type"`
}

// ExecutionContext holds all surrounding context for the task.
type ExecutionContext struct {
	Knowledge []knowledge.ContextItem `json:"knowledge"`
	Extra     map[string]any          `json:"extra,omitempty"`
}

// VerificationStep describes a command to run to verify task completion.
type VerificationStep struct {
	Command          string `json:"command,omitempty"`
	ExpectedExitCode int    `json:"expected_exit_code"`
	Description      string `json:"description"`
	Timeout          string `json:"timeout,omitempty"`
}
