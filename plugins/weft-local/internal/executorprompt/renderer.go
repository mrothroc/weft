// Package executorprompt owns the SDLC-vocabulary prompt blocks that the
// host engine adapters splice verbatim via Quest.RenderedSections
// (relocated from the host prompt builders in R3 A7). It is the home for
// any future SDLC prompt sections.
package executorprompt

import "strings"

const acceptanceCriteriaHeading = "## Acceptance Criteria"

// Renderer renders SDLC prompt sections for hydrated executor quests.
type Renderer struct{}

// New returns the default SDLC prompt renderer.
func New() *Renderer {
	return &Renderer{}
}

// RenderSections returns SDLC-owned prompt sections for the host to splice
// verbatim into executor prompts.
func (Renderer) RenderSections(acceptanceCriteria string) []string {
	if acceptanceCriteria == "" {
		return nil
	}
	return []string{acceptanceCriteriaHeading + "\n" + acceptanceCriteria}
}

// RenderAcceptanceBlock renders the acceptance block for the workflow
// preamble path. Unlike RenderSections it TrimSpaces the criteria to
// match the host preamble's historical byte layout. Returns "" when there
// are no criteria.
func (Renderer) RenderAcceptanceBlock(acceptanceCriteria string) string {
	trimmed := strings.TrimSpace(acceptanceCriteria)
	if trimmed == "" {
		return ""
	}
	return acceptanceCriteriaHeading + "\n" + trimmed
}
