package storage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
)

// Default "Backlog" hierarchy for tasks filed without an explicit journey.
//
// weft-local mirrors the cloud store's behavior: a project-only task create
// resolves-or-creates a deterministic default epic + journey named "Backlog" so
// the task is always journey-attached and therefore migrates cleanly across the
// OSS<->cloud boundary (a journey-less task exports without a journey and is
// dropped as unsupported on cloud migrate).
//
// PARITY: the name and descriptions below are kept VERBATIM in parity with
// the hosted provider's storage defaults (DefaultBacklogName,
// DefaultBacklogEpicDescription, DefaultBacklogJourneyDescription). They are
// duplicated here rather than imported because that provider is a separate Go
// module that weft-local cannot import. Keep the three constants in sync with it.
const DefaultBacklogName = "Backlog"

const (
	DefaultBacklogEpicDescription    = "Default container for tasks filed without an explicit journey."
	DefaultBacklogJourneyDescription = "Default backlog journey for tasks filed without an explicit journey."
)

// DefaultBacklogEpicID derives the deterministic default-epic id for a project.
// It is a pure function of the project id: weft-local is single-tenant, so —
// unlike cloud's (tenant, project) key — there is no tenant segment. The output
// is 16 hex chars, indistinguishable in shape from model.GenerateID() so
// downstream code that assumes the local id format is unaffected. The
// "weft:default-epic:v1:" prefix mirrors cloud's versioned domain separation
// and keeps the epic and journey ids distinct.
func DefaultBacklogEpicID(projectID string) string {
	return defaultContainerID("weft:default-epic:v1:" + projectID)
}

// DefaultBacklogJourneyID derives the deterministic default-journey id for a
// project. See DefaultBacklogEpicID for the format and parity rationale.
func DefaultBacklogJourneyID(projectID string) string {
	return defaultContainerID("weft:default-journey:v1:" + projectID)
}

// defaultContainerID hashes a prefixed key to a 16-hex-char id, matching the
// width and encoding of model.GenerateID() (8 bytes -> hex). Deterministic:
// concurrent callers compute the same id instead of negotiating one.
func defaultContainerID(input string) string {
	sum := sha256.Sum256([]byte(input))
	return hex.EncodeToString(sum[:8])
}

// DefaultBacklogResult is the epic+journey pair resolved (or created) by
// EnsureDefaultBacklog.
type DefaultBacklogResult struct {
	EpicID    string
	JourneyID string
}

// DefaultBacklogEnsurer resolves-or-creates a project's deterministic default
// "Backlog" epic+journey. It parallels the cloud store's DefaultJourneyEnsurer
// seam. Implementations MUST be idempotent: repeated calls for the same project
// return the same ids and never create a second pair.
type DefaultBacklogEnsurer interface {
	EnsureDefaultBacklog(ctx context.Context, projectID string) (DefaultBacklogResult, error)
}
