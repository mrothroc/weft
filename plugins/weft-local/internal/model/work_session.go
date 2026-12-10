package model

import "time"

// WorkSessionStatus is the lifecycle status of a work session.
//
// The set is intentionally small and domain-neutral: a session is either
// currently being worked on (active), cleanly closed (ended), or marked as
// abandoned without normal completion (abandoned), revoked after loss of
// ownership, or cancelled by its caller. Plugins layer their own
// semantics on top (e.g. "ended" + an SDLC review gate decides whether the
// session counts toward a release-readiness signal); core stays generic.
type WorkSessionStatus string

const (
	WorkSessionStatusActive    WorkSessionStatus = "active"
	WorkSessionStatusEnded     WorkSessionStatus = "ended"
	WorkSessionStatusAbandoned WorkSessionStatus = "abandoned"
	WorkSessionStatusRevoked   WorkSessionStatus = "revoked"
	WorkSessionStatusCancelled WorkSessionStatus = "cancelled"
)

// WorkSession is a domain-neutral record that an agent (or human, in the
// future) began working on one or more target work-items, with the
// workspace baseline. It captures which agent on which workspace commit acted
// on which work item without carrying the retired after-the-fact primer and
// waiver attachment surface.
type WorkSession struct {
	ID              string            `json:"id"`
	AgentID         string            `json:"agent_id"`
	TaskID          string            `json:"task_id,omitempty"`
	ReleaseID       string            `json:"release_id,omitempty"`
	RepoRoot        string            `json:"repo_root"`
	BaselineGitSHA  string            `json:"baseline_git_sha,omitempty"`
	DirtyTreeHash   string            `json:"dirty_tree_hash,omitempty"`
	ExecutionSource string            `json:"execution_source"`
	Status          WorkSessionStatus `json:"status"`
	StartedAt       time.Time         `json:"started_at"`
	EndedAt         *time.Time        `json:"ended_at,omitempty"`
	Metadata        map[string]string `json:"metadata,omitempty"`
	CreatedAt       time.Time         `json:"created_at"`
	UpdatedAt       time.Time         `json:"updated_at"`
}

// BeginWorkSession is the input DTO for starting a session. At least one of
// TaskID or ReleaseID must be non-empty; storage backends return ErrInvalid
// otherwise.
type BeginWorkSession struct {
	AgentID         string
	TaskID          string
	ReleaseID       string
	RepoRoot        string
	BaselineGitSHA  string
	DirtyTreeHash   string
	ExecutionSource string
	Metadata        map[string]string
}

// EndWorkSession is the input DTO for ending a session. Status must be one
// of the ended, abandoned, revoked or cancelled terminal statuses; storage backends
// return ErrInvalid otherwise. Ending an already-terminal session
// returns ErrConflict (optimistic concurrency). Metadata merges into the stored
// session atomically with the terminal transition, preserving baseline fields.
type EndWorkSession struct {
	Status   WorkSessionStatus
	Metadata map[string]string
}

// IsManagedDispatchSource identifies task sessions owned by daemon dispatch.
// Manual and CLI sessions have independent lifetimes and must not be superseded.
func IsManagedDispatchSource(source string) bool {
	return source == "daemon.enqueue" || source == "daemon.worker" || source == "daemon.redispatch"
}
