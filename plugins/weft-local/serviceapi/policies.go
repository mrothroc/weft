package serviceapi

import (
	"context"

	"wefthq.dev/weft/plugins/weft-local/model"
)

type PrimerRef struct {
	Type  string
	State string
}

type PrerequisiteResult struct {
	MayBegin        bool
	RequiredPrimers []PrimerRef
	Reason          string
	Refusal         error `json:"-"`
}

type PrerequisitePolicy interface {
	CheckPrerequisites(ctx context.Context, task *model.Task, force bool) (PrerequisiteResult, error)
}

// ClaimAuthorshipResult is the plugin-side transport for a claim-time
// authorship classification. Outcome stays a plain string here: the SDLC
// contract owns the enum, while shared handlers and local adapters exchange
// only dependency-neutral fields.
type ClaimAuthorshipResult struct {
	Allow   bool
	Outcome string
	Reason  string
}
