package storage

import (
	"regexp"
	"testing"
)

var hex16 = regexp.MustCompile(`^[0-9a-f]{16}$`)

// TestDefaultBacklogIDsAreDeterministic proves the ids are a stable pure
// function of the project id: the same project always yields the same pair, so
// resolve-or-create is idempotent across calls and processes.
func TestDefaultBacklogIDsAreDeterministic(t *testing.T) {
	const pid = "2f41422e998f039e"
	if got, want := DefaultBacklogEpicID(pid), DefaultBacklogEpicID(pid); got != want {
		t.Fatalf("epic id not stable: %q vs %q", got, want)
	}
	if got, want := DefaultBacklogJourneyID(pid), DefaultBacklogJourneyID(pid); got != want {
		t.Fatalf("journey id not stable: %q vs %q", got, want)
	}
}

// TestDefaultBacklogIDsAreLocalFormat proves the deterministic ids are 16 hex
// chars — indistinguishable from model.GenerateID() output — so code assuming
// the local id shape is unaffected.
func TestDefaultBacklogIDsAreLocalFormat(t *testing.T) {
	const pid = "abc123"
	for _, id := range []string{DefaultBacklogEpicID(pid), DefaultBacklogJourneyID(pid)} {
		if !hex16.MatchString(id) {
			t.Errorf("id %q is not 16 hex chars", id)
		}
	}
}

// TestDefaultBacklogEpicJourneyDistinct proves epic and journey ids differ for
// the same project (distinct prefixes), so they cannot collide in one table's
// keyspace or alias each other.
func TestDefaultBacklogEpicJourneyDistinct(t *testing.T) {
	const pid = "same-project"
	if DefaultBacklogEpicID(pid) == DefaultBacklogJourneyID(pid) {
		t.Fatalf("epic and journey ids collide for project %q", pid)
	}
}

// TestDefaultBacklogIDsPerProject proves different projects get different
// default hierarchies (no cross-project bleed).
func TestDefaultBacklogIDsPerProject(t *testing.T) {
	if DefaultBacklogEpicID("proj-a") == DefaultBacklogEpicID("proj-b") {
		t.Fatal("distinct projects share a default epic id")
	}
	if DefaultBacklogJourneyID("proj-a") == DefaultBacklogJourneyID("proj-b") {
		t.Fatal("distinct projects share a default journey id")
	}
}
