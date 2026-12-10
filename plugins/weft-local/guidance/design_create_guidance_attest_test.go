package guidance_test

import (
	"strings"
	"testing"

	guide "wefthq.dev/weft/plugins/weft-local/guidance"
)

// TestDesignCreateGuidanceRequiresAttest pins the guidance returned after a
// design is stored on weft-local. The bundled review is a structural check that
// never approves, so guidance that stops at "submit it for review" leaves the
// caller with no route to approval. The guidance must require designs attest and
// name who may supply the verdict: a reviewer that is neither the design's author
// nor the task's claimant.
func TestDesignCreateGuidanceRequiresAttest(t *testing.T) {
	g := guide.DesignCreateGuidance("task-1")

	var commands strings.Builder
	for _, step := range g.RequiredActions {
		commands.WriteString(step.Command)
		commands.WriteString(" ")
		commands.WriteString(step.Description)
		commands.WriteString("; ")
	}
	if !strings.Contains(commands.String(), "designs action=attest") {
		t.Errorf("store guidance requires no designs attest step: %s", commands.String())
	}
	for _, want := range []string{"structural", "status_transition", "null", "never approve", "independent", "author", "claimant", "structural_review_id"} {
		if !strings.Contains(g.Guidance, want) {
			t.Errorf("store guidance missing %q: %s", want, g.Guidance)
		}
	}
	// The verdict and reviewer kind stay placeholders: pre-filling
	// verdict=APPROVED nudges the caller to rubber-stamp the design.
	for _, want := range []string{"verdict=<APPROVED|NEEDS_REVISION>", "reviewer_kind=<agent|human>", "reviewer_id=<independent_reviewer_id>"} {
		if !strings.Contains(commands.String(), want) {
			t.Errorf("store guidance must leave %q a placeholder: %s", want, commands.String())
		}
	}
}

// TestRevisionGuidanceRequiresNewAttestation pins the guidance returned when a
// needs_design task is claimed. The structural review does not approve, so an
// attestation recorded for an earlier revision cannot carry the revised one. The
// guidance must send the caller through the structural review and a NEW
// independent attestation rather than "submit for review until approved".
func TestRevisionGuidanceRequiresNewAttestation(t *testing.T) {
	g := guide.RevisionGuidance("task-1", "design task")

	var commands strings.Builder
	for _, step := range g.RequiredActions {
		commands.WriteString(step.Command)
		commands.WriteString(" ")
		commands.WriteString(step.Description)
		commands.WriteString("; ")
	}
	for _, want := range []string{"designs action=review", "designs action=attest"} {
		if !strings.Contains(commands.String(), want) {
			t.Errorf("revision guidance missing %q: %s", want, commands.String())
		}
	}
	if !strings.Contains(commands.String(), "verdict=<APPROVED|NEEDS_REVISION>") {
		t.Errorf("revision guidance must leave the verdict a placeholder: %s", commands.String())
	}
	for _, want := range []string{"new independent attestation", "does not approve", "structural review"} {
		if !strings.Contains(g.Guidance, want) {
			t.Errorf("revision guidance missing %q: %s", want, g.Guidance)
		}
	}
}
